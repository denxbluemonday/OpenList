// Limitations of the IceyFile provider API (all verified live against the
// burner account, not driver bugs):
//
//   - Upload is blocked server-side. POST /file/upload makes the API server
//     fetch https://srv2.iceyfile.net/api_upload_handler, which Cloudflare
//     answers with a "Just a moment..." managed challenge ("Enable JavaScript
//     and cookies to continue"); the API then replies _status:"error". This
//     happens for every client (curl and this Go driver), so Put cannot succeed
//     until the provider fixes its upload handler.
//
//   - Moving or copying into the account root is not supported. /file/move and
//     /folder/move require new_parent_folder_id to reference a real folder row,
//     but the account root has none: 0 returns "Could not find the destination
//     folder id defined by new_parent_folder_id" and blank returns "Please
//     provide the new_parent_folder_id param". Move/Copy therefore return a
//     clear error when the destination is the account root. Workaround: set
//     root_folder_id to a real folder id so the mount root is a real folder.
//
//   - Copying a folder has no server-side endpoint; Copy returns
//     errs.NotImplement so the framework falls back to a download+upload copy.
//
//   - The API usually returns HTTP 200 even for errors, signalling them through
//     _status:"error" + "response" (see baseResp.Err), so HTTP status alone is
//     not a reliable success check.
package iceyfile

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

type IceyFile struct {
	model.Storage
	Addition

	loginMu     sync.Mutex
	accessToken string
	accountID   string
}

func (d *IceyFile) Config() driver.Config {
	return config
}

func (d *IceyFile) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *IceyFile) Init(ctx context.Context) error {
	d.Key1 = strings.TrimSpace(d.Key1)
	d.Key2 = strings.TrimSpace(d.Key2)
	if d.Key1 == "" || d.Key2 == "" {
		return fmt.Errorf("IceyFile: key1 and key2 are required")
	}
	d.RootFolderID = strings.TrimSpace(d.RootFolderID)

	// Authorize and validate the keys through the account endpoint.
	if err := d.login(ctx); err != nil {
		return err
	}
	var info accountInfoResp
	if err := d.request(ctx, "/account/info", nil, &info); err != nil {
		return fmt.Errorf("IceyFile: failed to validate keys: %w", err)
	}
	return nil
}

func (d *IceyFile) Drop(ctx context.Context) error {
	return nil
}

func (d *IceyFile) GetRoot(ctx context.Context) (model.Obj, error) {
	return &model.Object{
		ID:       d.RootFolderID,
		Path:     "/",
		Name:     "root",
		IsFolder: true,
		Modified: d.GetStorage().Modified,
	}, nil
}

func (d *IceyFile) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	parentID := ""
	if dir != nil {
		parentID = strings.TrimSpace(dir.GetID())
	}
	parentPath := "/"
	if dir != nil && dir.GetPath() != "" {
		parentPath = dir.GetPath()
	}

	params := map[string]string{}
	if parentID != "" {
		params["parent_folder_id"] = parentID
	}

	var resp listingResp
	if err := d.request(ctx, "/folder/listing", params, &resp); err != nil {
		return nil, fmt.Errorf("IceyFile: failed to list %q: %w", parentPath, err)
	}

	objs := make([]model.Obj, 0, len(resp.Data.Folders)+len(resp.Data.Files))
	for _, f := range resp.Data.Folders {
		name := strings.TrimSpace(f.FolderName)
		if name == "" {
			continue
		}
		modified := parseIceyTime(f.DateUpdated)
		if modified.IsZero() {
			modified = parseIceyTime(f.DateAdded)
		}
		objs = append(objs, &model.Object{
			ID:       strings.TrimSpace(f.ID),
			Path:     joinObjectPath(parentPath, name),
			Name:     name,
			IsFolder: true,
			Modified: modified,
		})
	}
	for _, f := range resp.Data.Files {
		name := strings.TrimSpace(f.Filename)
		if name == "" {
			continue
		}
		objs = append(objs, &model.Object{
			ID:       strings.TrimSpace(f.ID),
			Path:     joinObjectPath(parentPath, name),
			Name:     name,
			Size:     parseIceySize(f.FileSize),
			IsFolder: false,
			Modified: parseIceyTime(&f.UploadedDate),
		})
	}
	return objs, nil
}

func (d *IceyFile) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file == nil {
		return nil, fmt.Errorf("IceyFile: file is nil")
	}
	if file.IsDir() {
		return nil, fmt.Errorf("IceyFile: cannot download a folder")
	}
	id := strings.TrimSpace(file.GetID())
	if id == "" {
		return nil, fmt.Errorf("IceyFile: missing file id for %q", file.GetName())
	}

	var resp downloadResp
	if err := d.request(ctx, "/file/download", map[string]string{"file_id": id}, &resp); err != nil {
		return nil, fmt.Errorf("IceyFile: failed to get download link: %w", err)
	}
	url := strings.TrimSpace(resp.Data.DownloadURL)
	if url == "" {
		return nil, fmt.Errorf("IceyFile: file/download returned no url")
	}
	// IceyFile serves a direct download URL: hand it to the client via 302.
	// OpenList may still proxy it when web_proxy / down_proxy_url is set.
	return &model.Link{URL: url}, nil
}

// --- write operations ---

func (d *IceyFile) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	name := strings.TrimSpace(dirName)
	if name == "" {
		return nil, fmt.Errorf("IceyFile: empty dir name")
	}
	params := map[string]string{"folder_name": name}
	if parentDir != nil {
		if id := strings.TrimSpace(parentDir.GetID()); id != "" {
			params["parent_id"] = id
		}
	}

	var resp createFolderResp
	if err := d.request(ctx, "/folder/create", params, &resp); err != nil {
		return nil, fmt.Errorf("IceyFile: failed to create folder: %w", err)
	}
	parentPath := "/"
	if parentDir != nil && parentDir.GetPath() != "" {
		parentPath = parentDir.GetPath()
	}
	return &model.Object{
		ID:       strings.TrimSpace(resp.Data.ID),
		Path:     joinObjectPath(parentPath, name),
		Name:     name,
		IsFolder: true,
		Modified: time.Now(),
	}, nil
}

func (d *IceyFile) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("IceyFile: src or dst is nil")
	}
	dstID := strings.TrimSpace(dstDir.GetID())
	if dstID == "" {
		return nil, fmt.Errorf("IceyFile: the provider API cannot move items into the account root")
	}
	id := strings.TrimSpace(srcObj.GetID())
	if id == "" {
		return nil, fmt.Errorf("IceyFile: missing id for %q", srcObj.GetName())
	}

	var resp baseResp
	if srcObj.IsDir() {
		if err := d.request(ctx, "/folder/move", map[string]string{
			"folder_id":            id,
			"new_parent_folder_id": dstID,
		}, &resp); err != nil {
			return nil, fmt.Errorf("IceyFile: failed to move folder: %w", err)
		}
	} else {
		if err := d.request(ctx, "/file/move", map[string]string{
			"file_id":              id,
			"new_parent_folder_id": dstID,
		}, &resp); err != nil {
			return nil, fmt.Errorf("IceyFile: failed to move file: %w", err)
		}
	}
	return &model.Object{
		ID:       id,
		Path:     joinObjectPath(dstDir.GetPath(), srcObj.GetName()),
		Name:     srcObj.GetName(),
		Size:     srcObj.GetSize(),
		Modified: srcObj.ModTime(),
		IsFolder: srcObj.IsDir(),
	}, nil
}

func (d *IceyFile) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	if srcObj == nil {
		return nil, fmt.Errorf("IceyFile: src is nil")
	}
	name := strings.TrimSpace(newName)
	if name == "" {
		return nil, fmt.Errorf("IceyFile: empty new name")
	}
	id := strings.TrimSpace(srcObj.GetID())
	if id == "" {
		return nil, fmt.Errorf("IceyFile: missing id for %q", srcObj.GetName())
	}

	var resp baseResp
	if srcObj.IsDir() {
		if err := d.request(ctx, "/folder/edit", map[string]string{
			"folder_id":   id,
			"folder_name": name,
		}, &resp); err != nil {
			return nil, fmt.Errorf("IceyFile: failed to rename folder: %w", err)
		}
	} else {
		if err := d.request(ctx, "/file/edit", map[string]string{
			"file_id":  id,
			"filename": name,
		}, &resp); err != nil {
			return nil, fmt.Errorf("IceyFile: failed to rename file: %w", err)
		}
	}
	return &model.Object{
		ID:       id,
		Path:     joinObjectPath(parentPathOf(srcObj.GetPath()), name),
		Name:     name,
		Size:     srcObj.GetSize(),
		Modified: srcObj.ModTime(),
		IsFolder: srcObj.IsDir(),
	}, nil
}

func (d *IceyFile) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("IceyFile: src or dst is nil")
	}
	if srcObj.IsDir() {
		// No folder copy endpoint; let the framework fall back to a
		// list+download+upload copy.
		return nil, errs.NotImplement
	}
	dstID := strings.TrimSpace(dstDir.GetID())
	if dstID == "" {
		return nil, fmt.Errorf("IceyFile: the provider API cannot copy items into the account root")
	}
	id := strings.TrimSpace(srcObj.GetID())
	if id == "" {
		return nil, fmt.Errorf("IceyFile: missing file id for %q", srcObj.GetName())
	}

	var resp copyResp
	if err := d.request(ctx, "/file/copy", map[string]string{
		"file_id":           id,
		"copy_to_folder_id": dstID,
	}, &resp); err != nil {
		return nil, fmt.Errorf("IceyFile: failed to copy file: %w", err)
	}
	newID := strings.TrimSpace(resp.NewFile.Data.ID)
	if newID == "" {
		return nil, fmt.Errorf("IceyFile: copy returned no new file id")
	}
	newName := strings.TrimSpace(resp.NewFile.Data.Filename)
	if newName == "" {
		newName = srcObj.GetName()
	}
	return &model.Object{
		ID:       newID,
		Path:     joinObjectPath(dstDir.GetPath(), newName),
		Name:     newName,
		Size:     srcObj.GetSize(),
		Modified: time.Now(),
		IsFolder: false,
	}, nil
}

func (d *IceyFile) Remove(ctx context.Context, obj model.Obj) error {
	if obj == nil {
		return fmt.Errorf("IceyFile: object is nil")
	}
	id := strings.TrimSpace(obj.GetID())
	if id == "" {
		return fmt.Errorf("IceyFile: missing id for %q", obj.GetName())
	}

	var resp baseResp
	if obj.IsDir() {
		if err := d.request(ctx, "/folder/delete", map[string]string{"folder_id": id}, &resp); err != nil {
			return fmt.Errorf("IceyFile: failed to delete folder: %w", err)
		}
	} else {
		if err := d.request(ctx, "/file/delete", map[string]string{"file_id": id}, &resp); err != nil {
			return fmt.Errorf("IceyFile: failed to delete file: %w", err)
		}
	}
	return nil
}

func (d *IceyFile) GetArchiveMeta(ctx context.Context, obj model.Obj, args model.ArchiveArgs) (model.ArchiveMeta, error) {
	return nil, errs.NotImplement
}

func (d *IceyFile) ListArchive(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *IceyFile) Extract(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) (*model.Link, error) {
	return nil, errs.NotImplement
}

func (d *IceyFile) ArchiveDecompress(ctx context.Context, srcObj, dstDir model.Obj, args model.ArchiveDecompressArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

var (
	_ driver.Driver       = (*IceyFile)(nil)
	_ driver.GetRooter    = (*IceyFile)(nil)
	_ driver.IRootId      = (*Addition)(nil)
	_ driver.MkdirResult  = (*IceyFile)(nil)
	_ driver.MoveResult   = (*IceyFile)(nil)
	_ driver.RenameResult = (*IceyFile)(nil)
	_ driver.CopyResult   = (*IceyFile)(nil)
	_ driver.Remove       = (*IceyFile)(nil)
	_ driver.PutResult    = (*IceyFile)(nil)
)
