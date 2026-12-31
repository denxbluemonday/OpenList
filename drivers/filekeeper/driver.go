// Package filekeeper implements the FileKeeper driver.
// Provider API limits: it cannot delete files/folders, forbids file cloning
// (Copy falls back to download+upload), and cannot move a file back to the
// account root (file/set_folder rejects fld_id=0); folders can only be renamed.
package filekeeper

import (
	"context"
	"fmt"
	stdpath "path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

type FileKeeper struct {
	model.Storage
	Addition

	// size cache for the flat /file/list result (file_code -> size)
	sizeMu  sync.Mutex
	sizeMap map[string]int64
	sizeAt  time.Time
}

func (d *FileKeeper) Config() driver.Config {
	return config
}

func (d *FileKeeper) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *FileKeeper) Init(ctx context.Context) error {
	d.APIKey = strings.TrimSpace(d.APIKey)
	if d.APIKey == "" {
		return fmt.Errorf("FileKeeper: api_key is required")
	}
	if strings.TrimSpace(d.APIBase) == "" {
		d.APIBase = DefaultAPIBase
	}
	if strings.TrimSpace(d.RootFolderID) == "" {
		d.RootFolderID = "0"
	}
	if _, err := d.rootFolderID(); err != nil {
		return err
	}

	// Validate the credentials through the account endpoint.
	var info accountInfoResp
	if err := d.request(ctx, "/account/info", nil, &info); err != nil {
		return fmt.Errorf("FileKeeper: failed to validate api_key: %w", err)
	}
	return info.Err()
}

func (d *FileKeeper) Drop(ctx context.Context) error {
	return nil
}

func (d *FileKeeper) GetRoot(ctx context.Context) (model.Obj, error) {
	fldID, err := d.rootFolderID()
	if err != nil {
		return nil, err
	}
	return &model.Object{
		ID:       folderObjectID(fldID),
		Path:     "/",
		Name:     "root",
		IsFolder: true,
		Modified: d.GetStorage().Modified,
	}, nil
}

func (d *FileKeeper) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	fldID, err := d.rootFolderID()
	if err != nil {
		return nil, err
	}
	if dir != nil && strings.TrimSpace(dir.GetID()) != "" {
		fldID, err = parseFolderID(dir.GetID())
		if err != nil {
			return nil, err
		}
	}
	parentPath := "/"
	if dir != nil && dir.GetPath() != "" {
		parentPath = dir.GetPath()
	}

	var resp folderListResp
	if err := d.request(ctx, "/folder/list", map[string]string{
		"fld_id": fmt.Sprintf("%d", fldID),
	}, &resp); err != nil {
		return nil, fmt.Errorf("FileKeeper: failed to list folder %d: %w", fldID, err)
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}

	objs := make([]model.Obj, 0, len(resp.Result.Folders)+len(resp.Result.Files))
	for _, folder := range resp.Result.Folders {
		name := strings.TrimSpace(folder.Name)
		if name == "" {
			continue
		}
		objs = append(objs, &model.Object{
			ID:       folderObjectID(folder.FldID),
			Path:     joinObjectPath(parentPath, name),
			Name:     name,
			IsFolder: true,
		})
	}

	if len(resp.Result.Files) > 0 {
		sizes := d.cachedFileSizes(ctx) // best-effort; a nil map is fine
		mod := time.Now()
		for _, file := range resp.Result.Files {
			name := strings.TrimSpace(file.Name)
			if name == "" {
				continue
			}
			obj := &model.Object{
				ID:       fileObjectID(file.FileCode),
				Path:     joinObjectPath(parentPath, name),
				Name:     name,
				Size:     sizes[file.FileCode],
				Modified: parseFileKeeperTime(file.Uploaded),
				IsFolder: false,
			}
			if obj.Modified.IsZero() {
				obj.Modified = mod
			}
			objs = append(objs, obj)
		}
	}
	return objs, nil
}

func (d *FileKeeper) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file == nil {
		return nil, fmt.Errorf("FileKeeper: file is nil")
	}
	if file.IsDir() {
		return nil, fmt.Errorf("FileKeeper: cannot download a folder")
	}
	code := fileCodeOf(file.GetID())
	if code == "" {
		return nil, fmt.Errorf("FileKeeper: missing file_code for %q", file.GetName())
	}

	var resp directLinkResp
	if err := d.request(ctx, "/file/direct_link", map[string]string{
		"file_code": code,
	}, &resp); err != nil {
		return nil, fmt.Errorf("FileKeeper: failed to get download link: %w", err)
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}
	url := strings.TrimSpace(resp.Result.URL)
	if url == "" {
		return nil, fmt.Errorf("FileKeeper: direct_link returned an empty url")
	}
	// FileKeeper supports direct 302 redirects, so the CDN link is returned
	// as-is; OpenList may still proxy it when web_proxy / down_proxy_url is set.
	return &model.Link{URL: url}, nil
}

// --- write operations ---
//
// MakeDir, Rename and (file) Move use the documented FileKeeper API. The API
// exposes no delete operation and forbids file cloning ("This function not
// allowed in API"), so Remove is unsupported and Copy falls back to the
// framework's list+download+upload transfer. Files cannot be moved back to the
// account root and folders cannot be re-parented.

func (d *FileKeeper) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	if parentDir == nil {
		return nil, fmt.Errorf("FileKeeper: parent dir is nil")
	}
	name := strings.TrimSpace(dirName)
	if name == "" {
		return nil, fmt.Errorf("FileKeeper: empty dir name")
	}
	parentID, err := parseFolderID(parentDir.GetID())
	if err != nil {
		return nil, err
	}

	var resp folderCreateResp
	if err := d.request(ctx, "/folder/create", map[string]string{
		"name":      name,
		"parent_id": strconv.FormatInt(parentID, 10),
	}, &resp); err != nil {
		return nil, fmt.Errorf("FileKeeper: failed to create folder: %w", err)
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}

	id := resp.Result.FldID
	if id == 0 {
		// The API answered OK without returning an id (e.g. the folder already
		// exists); resolve it by listing the parent.
		id = d.findChildFolderID(ctx, parentID, name)
	}
	return &model.Object{
		ID:       folderObjectID(id),
		Path:     joinObjectPath(parentDir.GetPath(), name),
		Name:     name,
		IsFolder: true,
		Modified: time.Now(),
	}, nil
}

// findChildFolderID looks up the numeric id of a child folder by name.
func (d *FileKeeper) findChildFolderID(ctx context.Context, parentID int64, name string) int64 {
	var resp folderListResp
	if err := d.request(ctx, "/folder/list", map[string]string{
		"fld_id": strconv.FormatInt(parentID, 10),
	}, &resp); err != nil {
		return 0
	}
	if resp.Err() != nil {
		return 0
	}
	for _, folder := range resp.Result.Folders {
		if strings.EqualFold(strings.TrimSpace(folder.Name), name) {
			return folder.FldID
		}
	}
	return 0
}

func (d *FileKeeper) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("FileKeeper: src or dst is nil")
	}
	if srcObj.IsDir() {
		// The API can only move files between folders (file/set_folder); it
		// cannot re-parent a folder. Fail fast instead of triggering the
		// recursive transfer fallback, which would leave the source behind.
		return nil, fmt.Errorf("FileKeeper: the provider API cannot move folders")
	}
	code := fileCodeOf(srcObj.GetID())
	if code == "" {
		return nil, fmt.Errorf("FileKeeper: missing file_code for %q", srcObj.GetName())
	}
	dstID, err := parseFolderID(dstDir.GetID())
	if err != nil {
		return nil, err
	}
	if dstID == 0 {
		// file/set_folder rejects the account root (fld_id=0), so a file cannot
		// be moved back to the root through the API.
		return nil, fmt.Errorf("FileKeeper: the provider API cannot move files into the root folder")
	}
	if err := d.moveFileToFolder(ctx, code, dstID); err != nil {
		return nil, fmt.Errorf("FileKeeper: failed to move file: %w", err)
	}
	return &model.Object{
		ID:       fileObjectID(code),
		Path:     joinObjectPath(dstDir.GetPath(), srcObj.GetName()),
		Name:     srcObj.GetName(),
		Size:     srcObj.GetSize(),
		Modified: srcObj.ModTime(),
		IsFolder: false,
	}, nil
}

func (d *FileKeeper) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	if srcObj == nil {
		return nil, fmt.Errorf("FileKeeper: src is nil")
	}
	name := strings.TrimSpace(newName)
	if name == "" {
		return nil, fmt.Errorf("FileKeeper: empty new name")
	}

	var resp statusMsg
	if srcObj.IsDir() {
		id, err := parseFolderID(srcObj.GetID())
		if err != nil {
			return nil, err
		}
		if err := d.request(ctx, "/folder/rename", map[string]string{
			"fld_id": strconv.FormatInt(id, 10),
			"name":   name,
		}, &resp); err != nil {
			return nil, fmt.Errorf("FileKeeper: failed to rename folder: %w", err)
		}
	} else {
		code := fileCodeOf(srcObj.GetID())
		if code == "" {
			return nil, fmt.Errorf("FileKeeper: missing file_code for %q", srcObj.GetName())
		}
		if err := d.request(ctx, "/file/rename", map[string]string{
			"file_code": code,
			"name":      name,
		}, &resp); err != nil {
			return nil, fmt.Errorf("FileKeeper: failed to rename file: %w", err)
		}
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}
	return &model.Object{
		ID:       srcObj.GetID(),
		Path:     stdpath.Join(stdpath.Dir(srcObj.GetPath()), name),
		Name:     name,
		Size:     srcObj.GetSize(),
		Modified: srcObj.ModTime(),
		IsFolder: srcObj.IsDir(),
	}, nil
}

func (d *FileKeeper) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	// FileKeeper disables file cloning in its API ("This function not allowed
	// in API"), so let the framework fall back to a list+download+upload copy.
	return nil, errs.NotImplement
}

func (d *FileKeeper) Remove(ctx context.Context, obj model.Obj) error {
	// The FileKeeper API exposes no delete operation; deletion is only
	// available through the website. Report it as unsupported.
	return errs.NewErr(errs.NotImplement, "FileKeeper: the provider API does not support deleting files or folders")
}

func (d *FileKeeper) GetArchiveMeta(ctx context.Context, obj model.Obj, args model.ArchiveArgs) (model.ArchiveMeta, error) {
	return nil, errs.NotImplement
}

func (d *FileKeeper) ListArchive(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *FileKeeper) Extract(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) (*model.Link, error) {
	return nil, errs.NotImplement
}

func (d *FileKeeper) ArchiveDecompress(ctx context.Context, srcObj, dstDir model.Obj, args model.ArchiveDecompressArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

var (
	_ driver.Driver       = (*FileKeeper)(nil)
	_ driver.GetRooter    = (*FileKeeper)(nil)
	_ driver.IRootId      = (*Addition)(nil)
	_ driver.MkdirResult  = (*FileKeeper)(nil)
	_ driver.MoveResult   = (*FileKeeper)(nil)
	_ driver.RenameResult = (*FileKeeper)(nil)
	_ driver.CopyResult   = (*FileKeeper)(nil)
	_ driver.Remove       = (*FileKeeper)(nil)
	_ driver.PutResult    = (*FileKeeper)(nil)
)
