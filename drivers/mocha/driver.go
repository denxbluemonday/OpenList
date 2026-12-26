package mocha

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

type Mocha struct {
	model.Storage
	Addition
}

func (d *Mocha) Config() driver.Config {
	return config
}

func (d *Mocha) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *Mocha) Init(ctx context.Context) error {
	d.APIKey = strings.TrimSpace(d.APIKey)
	if d.APIKey == "" {
		return fmt.Errorf("Mocha: api_key is required")
	}
	d.RootFolderPath = d.rootPath()

	// Validate the credentials by listing the configured root path.
	var resp listResp
	if err := d.request(ctx, http.MethodGet, "/api/files", map[string]string{
		"path": ensureTrailingSlash(d.RootFolderPath),
	}, nil, &resp); err != nil {
		return fmt.Errorf("Mocha: failed to validate api_key: %w", err)
	}
	return nil
}

func (d *Mocha) Drop(ctx context.Context) error {
	return nil
}

func (d *Mocha) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	dirPath := d.dirPathOf(dir)

	objs := make([]model.Obj, 0)
	// Folders and their metadata repeat on every page, so they are de-duplicated
	// by name while the file pages are followed through the cursor.
	seenFolders := make(map[string]bool)
	cursor := ""
	for page := 0; ; page++ {
		query := map[string]string{
			"path":  dirPath,
			"limit": strconv.Itoa(filesPageLimit),
		}
		if cursor != "" {
			query["cursor"] = cursor
		}

		var resp listResp
		if err := d.request(ctx, http.MethodGet, "/api/files", query, nil, &resp); err != nil {
			return nil, fmt.Errorf("Mocha: failed to list %q: %w", dirPath, err)
		}

		for _, raw := range resp.Folders {
			name := strings.TrimSpace(raw)
			if name == "" || seenFolders[name] {
				continue
			}
			seenFolders[name] = true
			obj := &model.Object{
				ID:       joinObjectPath(dirPath, name),
				Path:     joinObjectPath(dirPath, name),
				Name:     name,
				IsFolder: true,
				Modified: parseMochaTime(resp.FolderDates[name]),
			}
			if obj.Modified.IsZero() {
				obj.Modified = time.Now()
			}
			objs = append(objs, obj)
		}

		for _, f := range resp.Files {
			name := strings.TrimSpace(f.OriginalName)
			if name == "" {
				continue
			}
			obj := &model.Object{
				ID:       strings.TrimSpace(f.ID),
				Path:     joinObjectPath(dirPath, name),
				Name:     name,
				Size:     f.Size,
				Modified: parseMochaTime(f.CreatedAt),
				IsFolder: false,
			}
			if obj.Modified.IsZero() {
				obj.Modified = time.Now()
			}
			objs = append(objs, obj)
		}

		if !resp.HasMore || resp.NextCursor == nil || strings.TrimSpace(*resp.NextCursor) == "" {
			break
		}
		cursor = strings.TrimSpace(*resp.NextCursor)
		if page >= 1000 { // safety valve
			break
		}
	}
	return objs, nil
}

func (d *Mocha) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file == nil {
		return nil, fmt.Errorf("Mocha: file is nil")
	}
	if file.IsDir() {
		return nil, fmt.Errorf("Mocha: cannot download a folder")
	}
	id := fileID(file)
	if id == "" {
		return nil, fmt.Errorf("Mocha: missing file id for %q", file.GetName())
	}

	var resp presignedResp
	if err := d.request(ctx, http.MethodGet, "/api/files/presigned", map[string]string{
		"fileId":      id,
		"disposition": "attachment",
	}, nil, &resp); err != nil {
		return nil, fmt.Errorf("Mocha: failed to get download link: %w", err)
	}
	url := strings.TrimSpace(resp.URL)
	if url == "" {
		return nil, fmt.Errorf("Mocha: presigned returned an empty url")
	}
	// Mocha supports 302 redirects: hand the signed CDN URL to the client.
	// OpenList may still proxy it when web_proxy / down_proxy_url is set.
	return &model.Link{URL: url}, nil
}

// --- write operations ---

func (d *Mocha) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	name := strings.TrimSpace(dirName)
	if name == "" {
		return nil, fmt.Errorf("Mocha: empty dir name")
	}
	parentPath := d.dirPathOf(parentDir)

	var resp statusResp
	if err := d.request(ctx, http.MethodPost, "/api/files/folders", nil, map[string]any{
		"path": parentPath,
		"name": name,
	}, &resp); err != nil {
		return nil, fmt.Errorf("Mocha: failed to create folder: %w", err)
	}
	if err := resp.Err("create folder"); err != nil {
		return nil, err
	}
	return &model.Object{
		ID:       joinObjectPath(parentPath, name),
		Path:     joinObjectPath(parentPath, name),
		Name:     name,
		IsFolder: true,
		Modified: time.Now(),
	}, nil
}

func (d *Mocha) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("Mocha: src or dst is nil")
	}
	toPath := d.dirPathOf(dstDir)

	body := map[string]any{"toPath": toPath}
	if srcObj.IsDir() {
		body["folderPath"] = ensureTrailingSlash(srcObj.GetPath())
	} else {
		id := fileID(srcObj)
		if id == "" {
			return nil, fmt.Errorf("Mocha: missing file id for %q", srcObj.GetName())
		}
		body["fileId"] = id
	}

	var resp moveResp
	if err := d.request(ctx, http.MethodPost, "/api/files/move", nil, body, &resp); err != nil {
		return nil, fmt.Errorf("Mocha: failed to move %q: %w", srcObj.GetName(), err)
	}
	if !resp.Success {
		return nil, fmt.Errorf("Mocha: move of %q did not succeed", srcObj.GetName())
	}
	return &model.Object{
		ID:       srcObj.GetID(),
		Path:     joinObjectPath(toPath, srcObj.GetName()),
		Name:     srcObj.GetName(),
		Size:     srcObj.GetSize(),
		Modified: srcObj.ModTime(),
		IsFolder: srcObj.IsDir(),
	}, nil
}

func (d *Mocha) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	if srcObj == nil {
		return nil, fmt.Errorf("Mocha: src is nil")
	}
	name := strings.TrimSpace(newName)
	if name == "" {
		return nil, fmt.Errorf("Mocha: empty new name")
	}

	var resp statusResp
	if srcObj.IsDir() {
		if err := d.request(ctx, http.MethodPatch, "/api/files/folders", nil, map[string]any{
			"path":    parentPathOf(srcObj.GetPath()),
			"oldName": srcObj.GetName(),
			"newName": name,
		}, &resp); err != nil {
			return nil, fmt.Errorf("Mocha: failed to rename folder: %w", err)
		}
	} else {
		id := fileID(srcObj)
		if id == "" {
			return nil, fmt.Errorf("Mocha: missing file id for %q", srcObj.GetName())
		}
		if err := d.request(ctx, http.MethodPatch, "/api/files/"+url.PathEscape(id), nil, map[string]any{
			"originalName": name,
		}, &resp); err != nil {
			return nil, fmt.Errorf("Mocha: failed to rename file: %w", err)
		}
	}
	if err := resp.Err("rename"); err != nil {
		return nil, err
	}
	return &model.Object{
		ID:       srcObj.GetID(),
		Path:     joinObjectPath(parentPathOf(srcObj.GetPath()), name),
		Name:     name,
		Size:     srcObj.GetSize(),
		Modified: srcObj.ModTime(),
		IsFolder: srcObj.IsDir(),
	}, nil
}

func (d *Mocha) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	// Mocha has no copy endpoint; let the framework fall back to a
	// list+download+upload copy.
	return nil, errs.NotImplement
}

func (d *Mocha) Remove(ctx context.Context, obj model.Obj) error {
	if obj == nil {
		return fmt.Errorf("Mocha: object is nil")
	}

	var resp statusResp
	if obj.IsDir() {
		if err := d.request(ctx, http.MethodDelete, "/api/files/folders", nil, map[string]any{
			"path": parentPathOf(obj.GetPath()),
			"name": obj.GetName(),
		}, &resp); err != nil {
			return fmt.Errorf("Mocha: failed to delete folder: %w", err)
		}
	} else {
		id := fileID(obj)
		if id == "" {
			return fmt.Errorf("Mocha: missing file id for %q", obj.GetName())
		}
		if err := d.request(ctx, http.MethodDelete, "/api/files/"+url.PathEscape(id), nil, nil, &resp); err != nil {
			return fmt.Errorf("Mocha: failed to delete file: %w", err)
		}
	}
	return resp.Err("remove")
}

func (d *Mocha) GetArchiveMeta(ctx context.Context, obj model.Obj, args model.ArchiveArgs) (model.ArchiveMeta, error) {
	return nil, errs.NotImplement
}

func (d *Mocha) ListArchive(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *Mocha) Extract(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) (*model.Link, error) {
	return nil, errs.NotImplement
}

func (d *Mocha) ArchiveDecompress(ctx context.Context, srcObj, dstDir model.Obj, args model.ArchiveDecompressArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

var (
	_ driver.Driver       = (*Mocha)(nil)
	_ driver.IRootPath    = (*Addition)(nil)
	_ driver.MkdirResult  = (*Mocha)(nil)
	_ driver.MoveResult   = (*Mocha)(nil)
	_ driver.RenameResult = (*Mocha)(nil)
	_ driver.CopyResult   = (*Mocha)(nil)
	_ driver.Remove       = (*Mocha)(nil)
	_ driver.PutResult    = (*Mocha)(nil)
)
