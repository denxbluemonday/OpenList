// Provider limitations of the UDrop API (all verified live against the burner
// account, not driver bugs):
//
//   - The API returns ids, sizes and account_id as JSON numbers (its own
//     documentation shows strings), so the driver decodes them with flexString.
//
//   - Deletes are soft: a removed file or folder stays in /folder/listing with
//     status "trash" (and parentId/folderId set to null). List only shows the
//     default ("") and "active" states, so trashed items stay hidden. There is
//     no purge endpoint.
//
//   - The provider /file/copy endpoint is broken: it answers
//     "Could not find file based on file_id." for every file, even though
//     /file/info finds it. Copy therefore returns errs.NotImplement and the
//     framework falls back to a download+upload copy.
//
//   - Files and folders cannot be moved or copied into the account root: the
//     root has no folder row, and new_parent_folder_id=0 answers
//     "Could not find the destination folder id defined by new_parent_folder_id".
//     Move returns errs.NotImplement when the destination is the root, so the
//     framework falls back to a download+upload transfer.
//
//   - The account root is addressed by omitting parent_folder_id; it is the
//     empty id (""). A real root folder can be pinned through root_folder_id.
//
//   - Downloads use a time-limited download_token but the URL is range-capable,
//     so OnlyProxy is false and OpenList 302-redirects clients to it.
package udrop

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

type Udrop struct {
	model.Storage
	Addition

	loginMu     sync.Mutex
	accessToken string
	accountID   string
}

func (d *Udrop) Config() driver.Config {
	return config
}

func (d *Udrop) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *Udrop) Init(ctx context.Context) error {
	d.Key1 = strings.TrimSpace(d.Key1)
	d.Key2 = strings.TrimSpace(d.Key2)
	if d.Key1 == "" || d.Key2 == "" {
		return fmt.Errorf("Udrop: key1 and key2 are required")
	}
	d.RootFolderID = strings.TrimSpace(d.RootFolderID)

	// Authorize and validate the keys through the account endpoint.
	if err := d.login(ctx); err != nil {
		return err
	}
	var info accountInfoResp
	if err := d.request(ctx, "/account/info", nil, &info); err != nil {
		return fmt.Errorf("Udrop: failed to validate keys: %w", err)
	}
	return nil
}

func (d *Udrop) Drop(ctx context.Context) error {
	return nil
}

func (d *Udrop) GetRoot(ctx context.Context) (model.Obj, error) {
	return &model.Object{
		ID:       d.RootFolderID,
		Path:     "/",
		Name:     "root",
		IsFolder: true,
		Modified: d.GetStorage().Modified,
	}, nil
}

func (d *Udrop) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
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
		return nil, fmt.Errorf("Udrop: failed to list %q: %w", parentPath, err)
	}

	objs := make([]model.Obj, 0, len(resp.Data.Folders)+len(resp.Data.Files))
	for _, f := range resp.Data.Folders {
		if !isVisible(f.Status) {
			continue
		}
		name := strings.TrimSpace(f.FolderName)
		if name == "" {
			continue
		}
		modified := parseUdropTime(f.DateUpdated)
		if modified.IsZero() {
			modified = parseUdropTime(f.DateAdded)
		}
		objs = append(objs, &model.Object{
			ID:       f.ID.String(),
			Path:     joinObjectPath(parentPath, name),
			Name:     name,
			IsFolder: true,
			Modified: modified,
		})
	}
	for _, f := range resp.Data.Files {
		if !isVisible(f.Status) {
			continue
		}
		name := strings.TrimSpace(f.Filename)
		if name == "" {
			continue
		}
		objs = append(objs, &model.Object{
			ID:       f.ID.String(),
			Path:     joinObjectPath(parentPath, name),
			Name:     name,
			Size:     parseSize(f.FileSize.String()),
			IsFolder: false,
			Modified: parseUdropTime(f.UploadedDate),
		})
	}
	return objs, nil
}

func (d *Udrop) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file == nil {
		return nil, fmt.Errorf("Udrop: file is nil")
	}
	if file.IsDir() {
		return nil, fmt.Errorf("Udrop: cannot download a folder")
	}
	id := strings.TrimSpace(file.GetID())
	if id == "" {
		return nil, fmt.Errorf("Udrop: missing file id for %q", file.GetName())
	}

	var resp downloadResp
	if err := d.request(ctx, "/file/download", map[string]string{"file_id": id}, &resp); err != nil {
		return nil, fmt.Errorf("Udrop: failed to get download link: %w", err)
	}
	url := strings.TrimSpace(resp.Data.DownloadURL)
	if url == "" {
		return nil, fmt.Errorf("Udrop: file/download returned no url")
	}
	// UDrop serves a direct, range-capable download URL: hand it to the client
	// via 302. OpenList may still proxy it when web_proxy / down_proxy_url is set.
	return &model.Link{URL: url}, nil
}

// --- write operations ---
//
// Backed by the YetiShare endpoints: /folder/create, /folder/edit,
// /file/edit, /folder/move, /file/move, /file/copy, /file/delete,
// /folder/delete and the multipart /file/upload.

func (d *Udrop) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	name := strings.TrimSpace(dirName)
	if name == "" {
		return nil, fmt.Errorf("Udrop: empty dir name")
	}
	params := map[string]string{"folder_name": name}
	if parentDir != nil {
		if id := strings.TrimSpace(parentDir.GetID()); id != "" {
			params["parent_id"] = id
		}
	}

	var resp createFolderResp
	if err := d.request(ctx, "/folder/create", params, &resp); err != nil {
		return nil, fmt.Errorf("Udrop: failed to create folder: %w", err)
	}
	parentPath := "/"
	if parentDir != nil && parentDir.GetPath() != "" {
		parentPath = parentDir.GetPath()
	}
	return &model.Object{
		ID:       resp.Data.ID.String(),
		Path:     joinObjectPath(parentPath, name),
		Name:     name,
		IsFolder: true,
		Modified: time.Now(),
	}, nil
}

func (d *Udrop) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("Udrop: src or dst is nil")
	}
	id := strings.TrimSpace(srcObj.GetID())
	if id == "" {
		return nil, fmt.Errorf("Udrop: missing id for %q", srcObj.GetName())
	}
	dstID := strings.TrimSpace(dstDir.GetID())
	if dstID == "" {
		return nil, errs.NewErr(errs.NotImplement, "Udrop: the provider API cannot move items into the account root")
	}

	var resp baseResp
	if srcObj.IsDir() {
		if err := d.request(ctx, "/folder/move", map[string]string{
			"folder_id":            id,
			"new_parent_folder_id": dstID,
		}, &resp); err != nil {
			return nil, fmt.Errorf("Udrop: failed to move folder: %w", err)
		}
	} else {
		if err := d.request(ctx, "/file/move", map[string]string{
			"file_id":              id,
			"new_parent_folder_id": dstID,
		}, &resp); err != nil {
			return nil, fmt.Errorf("Udrop: failed to move file: %w", err)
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

func (d *Udrop) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	if srcObj == nil {
		return nil, fmt.Errorf("Udrop: src is nil")
	}
	name := strings.TrimSpace(newName)
	if name == "" {
		return nil, fmt.Errorf("Udrop: empty new name")
	}
	id := strings.TrimSpace(srcObj.GetID())
	if id == "" {
		return nil, fmt.Errorf("Udrop: missing id for %q", srcObj.GetName())
	}

	var resp baseResp
	if srcObj.IsDir() {
		if err := d.request(ctx, "/folder/edit", map[string]string{
			"folder_id":   id,
			"folder_name": name,
		}, &resp); err != nil {
			return nil, fmt.Errorf("Udrop: failed to rename folder: %w", err)
		}
	} else {
		if err := d.request(ctx, "/file/edit", map[string]string{
			"file_id":  id,
			"filename": name,
		}, &resp); err != nil {
			return nil, fmt.Errorf("Udrop: failed to rename file: %w", err)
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

func (d *Udrop) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("Udrop: src or dst is nil")
	}
	if srcObj.IsDir() {
		// No folder copy endpoint; let the framework fall back to a
		// list+download+upload copy.
		return nil, errs.NotImplement
	}
	dstID := strings.TrimSpace(dstDir.GetID())
	if dstID == "" {
		return nil, errs.NewErr(errs.NotImplement, "Udrop: the provider API cannot copy items into the account root")
	}
	id := strings.TrimSpace(srcObj.GetID())
	if id == "" {
		return nil, fmt.Errorf("Udrop: missing file id for %q", srcObj.GetName())
	}

	var resp copyResp
	if err := d.request(ctx, "/file/copy", map[string]string{
		"file_id":           id,
		"copy_to_folder_id": dstID,
	}, &resp); err != nil {
		// The provider /file/copy endpoint is broken: it answers "Could not find
		// file based on file_id." for every file (verified live, upstream bug).
		// Report it as unimplemented so the framework falls back to a
		// download+upload copy instead of failing.
		return nil, errs.NotImplement
	}
	newID := strings.TrimSpace(resp.NewFile.Data.ID.String())
	if newID == "" {
		// Same provider bug: nothing was copied. Fall back.
		return nil, errs.NotImplement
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

func (d *Udrop) Remove(ctx context.Context, obj model.Obj) error {
	if obj == nil {
		return fmt.Errorf("Udrop: object is nil")
	}
	id := strings.TrimSpace(obj.GetID())
	if id == "" {
		return fmt.Errorf("Udrop: missing id for %q", obj.GetName())
	}

	var key, endpoint string
	if obj.IsDir() {
		key, endpoint = "folder_id", "/folder/delete"
	} else {
		key, endpoint = "file_id", "/file/delete"
	}
	if err := d.request(ctx, endpoint, map[string]string{key: id}, nil); err != nil {
		return fmt.Errorf("Udrop: failed to delete %q: %w", obj.GetName(), err)
	}
	return nil
}

func (d *Udrop) GetArchiveMeta(ctx context.Context, obj model.Obj, args model.ArchiveArgs) (model.ArchiveMeta, error) {
	return nil, errs.NotImplement
}

func (d *Udrop) ListArchive(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *Udrop) Extract(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) (*model.Link, error) {
	return nil, errs.NotImplement
}

func (d *Udrop) ArchiveDecompress(ctx context.Context, srcObj, dstDir model.Obj, args model.ArchiveDecompressArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

var (
	_ driver.Driver       = (*Udrop)(nil)
	_ driver.GetRooter    = (*Udrop)(nil)
	_ driver.IRootId      = (*Addition)(nil)
	_ driver.MkdirResult  = (*Udrop)(nil)
	_ driver.MoveResult   = (*Udrop)(nil)
	_ driver.RenameResult = (*Udrop)(nil)
	_ driver.CopyResult   = (*Udrop)(nil)
	_ driver.Remove       = (*Udrop)(nil)
	_ driver.PutResult    = (*Udrop)(nil)
)
