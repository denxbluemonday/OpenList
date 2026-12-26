// Package datavaults implements the DataVaults driver.
// Provider API limits: it cannot delete files/folders, cannot re-parent folders,
// and cannot move a file back to the account root (file/set_folder rejects
// fld_id=0), so Remove and folder move are unsupported; folders can only be
// renamed.
package datavaults

import (
	"context"
	"fmt"
	"net/http"
	stdpath "path"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

type DataVaults struct {
	model.Storage
	Addition

	// size cache for the flat /file/list result (file_code -> size)
	sizeMu  sync.Mutex
	sizeMap map[string]int64
	sizeAt  time.Time
}

func (d *DataVaults) Config() driver.Config {
	return config
}

func (d *DataVaults) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *DataVaults) Init(ctx context.Context) error {
	d.APIKey = strings.TrimSpace(d.APIKey)
	if d.APIKey == "" {
		return fmt.Errorf("DataVaults: api_key is required")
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
		return fmt.Errorf("DataVaults: failed to validate api_key: %w", err)
	}
	return info.Err()
}

func (d *DataVaults) Drop(ctx context.Context) error {
	return nil
}

func (d *DataVaults) GetRoot(ctx context.Context) (model.Obj, error) {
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

func (d *DataVaults) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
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
		return nil, fmt.Errorf("DataVaults: failed to list folder %d: %w", fldID, err)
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
		sizes := d.cachedFileSizes(ctx) // best-effort; nil map is fine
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
				Modified: parseDataVaultsTime(file.Uploaded),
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

func (d *DataVaults) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file == nil {
		return nil, fmt.Errorf("DataVaults: file is nil")
	}
	if file.IsDir() {
		return nil, fmt.Errorf("DataVaults: cannot download a folder")
	}
	code := fileCodeOf(file.GetID())
	if code == "" {
		return nil, fmt.Errorf("DataVaults: missing file_code for %q", file.GetName())
	}

	// The direct link is IP-bound: the tokenised CDN URL is only valid from the
	// IP that requested it. When an external download proxy (down_proxy_url) is
	// set, it is the proxy that downloads the file, so hand it the
	// /file/direct_link request (with the API key) and let it resolve the link
	// from its own IP — exactly like the pCloud V2 driver. Otherwise resolve the
	// link here and let OpenList's native proxy stream the result.
	if strings.TrimSpace(d.DownProxyURL) != "" {
		return &model.Link{
			URL: d.directLinkURL(code),
			Header: http.Header{
				"Accept":     []string{"application/json"},
				"Origin":     []string{DefaultOrigin},
				"Referer":    []string{DefaultReferer},
				"User-Agent": []string{d.userAgent()},
			},
		}, nil
	}

	var resp directLinkResp
	if err := d.request(ctx, "/file/direct_link", map[string]string{
		"file_code": code,
	}, &resp); err != nil {
		return nil, fmt.Errorf("DataVaults: failed to get download link: %w", err)
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}
	url := strings.TrimSpace(resp.Result.URL)
	if url == "" {
		return nil, fmt.Errorf("DataVaults: direct_link returned an empty url")
	}
	// The CDN link is a tokenised, IP-bound URL that must not be handed to the
	// client via 302, so it is always relayed by OpenList (native proxy).
	return &model.Link{URL: url}, nil
}

// --- write operations ---
//
// MakeDir, Move, Rename and Copy use the documented DataVaults file API. The
// provider API has no delete operation (every op name is answered with
// "Invalid operation") and cannot re-parent folders, so Remove and folder move
// are reported as unsupported. Folder copy falls back to the framework's
// recursive list+upload transfer.

func (d *DataVaults) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	if parentDir == nil {
		return nil, fmt.Errorf("DataVaults: parent dir is nil")
	}
	name := strings.TrimSpace(dirName)
	if name == "" {
		return nil, fmt.Errorf("DataVaults: empty dir name")
	}
	parentID, err := parseFolderID(parentDir.GetID())
	if err != nil {
		return nil, err
	}

	var resp folderCreateResp
	if err := d.request(ctx, "/folder/create", map[string]string{
		"parent_id": strconv.FormatInt(parentID, 10),
		"name":      name,
	}, &resp); err != nil {
		return nil, fmt.Errorf("DataVaults: failed to create folder: %w", err)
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
func (d *DataVaults) findChildFolderID(ctx context.Context, parentID int64, name string) int64 {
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

func (d *DataVaults) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("DataVaults: src or dst is nil")
	}
	if srcObj.IsDir() {
		// The API can only move files between folders (file/set_folder); it
		// cannot re-parent a folder. Fail fast instead of triggering the
		// recursive transfer fallback, which would leave the source behind.
		return nil, fmt.Errorf("DataVaults: the provider API cannot move folders")
	}
	code := fileCodeOf(srcObj.GetID())
	if code == "" {
		return nil, fmt.Errorf("DataVaults: missing file_code for %q", srcObj.GetName())
	}
	dstID, err := parseFolderID(dstDir.GetID())
	if err != nil {
		return nil, err
	}

	if dstID == 0 {
		// file/set_folder rejects the account root (fld_id=0), so a file cannot
		// be moved back to the root through the API.
		return nil, fmt.Errorf("DataVaults: the provider API cannot move files into the root folder")
	}
	if err := d.moveFileToFolder(ctx, code, dstID); err != nil {
		return nil, fmt.Errorf("DataVaults: failed to move file: %w", err)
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

func (d *DataVaults) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	if srcObj == nil {
		return nil, fmt.Errorf("DataVaults: src is nil")
	}
	name := strings.TrimSpace(newName)
	if name == "" {
		return nil, fmt.Errorf("DataVaults: empty new name")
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
			return nil, fmt.Errorf("DataVaults: failed to rename folder: %w", err)
		}
	} else {
		code := fileCodeOf(srcObj.GetID())
		if code == "" {
			return nil, fmt.Errorf("DataVaults: missing file_code for %q", srcObj.GetName())
		}
		if err := d.request(ctx, "/file/rename", map[string]string{
			"file_code": code,
			"name":      name,
		}, &resp); err != nil {
			return nil, fmt.Errorf("DataVaults: failed to rename file: %w", err)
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

func (d *DataVaults) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("DataVaults: src or dst is nil")
	}
	if srcObj.IsDir() {
		// The API has no folder clone; let the framework fall back to a
		// recursive list+upload copy.
		return nil, errs.NotImplement
	}
	code := fileCodeOf(srcObj.GetID())
	if code == "" {
		return nil, fmt.Errorf("DataVaults: missing file_code for %q", srcObj.GetName())
	}

	var clone cloneResp
	if err := d.request(ctx, "/file/clone", map[string]string{
		"file_code": code,
	}, &clone); err != nil {
		return nil, fmt.Errorf("DataVaults: failed to clone file: %w", err)
	}
	if err := clone.Err(); err != nil {
		return nil, err
	}
	newCode := strings.TrimSpace(clone.Result.FileCode)
	if newCode == "" {
		return nil, fmt.Errorf("DataVaults: clone returned no file_code")
	}

	dstID, err := parseFolderID(dstDir.GetID())
	if err != nil {
		return nil, err
	}
	// The clone is created in the account root; move it into dstDir unless the
	// destination is the root itself.
	if err := d.moveFileToFolder(ctx, newCode, dstID); err != nil {
		return nil, fmt.Errorf("DataVaults: cloned to %s but failed to move it: %w", newCode, err)
	}

	d.invalidateSizeCache()
	return &model.Object{
		ID:       fileObjectID(newCode),
		Path:     joinObjectPath(dstDir.GetPath(), srcObj.GetName()),
		Name:     srcObj.GetName(),
		Size:     srcObj.GetSize(),
		Modified: srcObj.ModTime(),
		IsFolder: false,
	}, nil
}

func (d *DataVaults) Remove(ctx context.Context, obj model.Obj) error {
	// The DataVaults API key exposes no delete operation; deletion is only
	// available through the website. Report it as unsupported.
	return errs.NewErr(errs.NotImplement, "DataVaults: the provider API does not support deleting files or folders")
}

func (d *DataVaults) GetArchiveMeta(ctx context.Context, obj model.Obj, args model.ArchiveArgs) (model.ArchiveMeta, error) {
	return nil, errs.NotImplement
}

func (d *DataVaults) ListArchive(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *DataVaults) Extract(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) (*model.Link, error) {
	return nil, errs.NotImplement
}

func (d *DataVaults) ArchiveDecompress(ctx context.Context, srcObj, dstDir model.Obj, args model.ArchiveDecompressArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

var (
	_ driver.Driver       = (*DataVaults)(nil)
	_ driver.GetRooter    = (*DataVaults)(nil)
	_ driver.IRootId      = (*Addition)(nil)
	_ driver.MkdirResult  = (*DataVaults)(nil)
	_ driver.MoveResult   = (*DataVaults)(nil)
	_ driver.RenameResult = (*DataVaults)(nil)
	_ driver.CopyResult   = (*DataVaults)(nil)
	_ driver.Remove       = (*DataVaults)(nil)
	_ driver.PutResult    = (*DataVaults)(nil)
)
