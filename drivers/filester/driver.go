// Package filester implements the Filester driver.
// Provider API limits: there is no rename endpoint (the move endpoints accept
// but ignore a name field) and no copy endpoint (Copy falls back to
// download+upload); delete lives at the root paths /file/delete and
// /folder/delete.
package filester

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

type Filester struct {
	model.Storage
	Addition
}

func (d *Filester) Config() driver.Config {
	return config
}

func (d *Filester) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *Filester) Init(ctx context.Context) error {
	d.APIKey = strings.TrimSpace(d.APIKey)
	if d.APIKey == "" {
		return fmt.Errorf("Filester: api_key is required")
	}
	if strings.TrimSpace(d.APIBase) == "" {
		d.APIBase = DefaultAPIBase
	}
	if strings.TrimSpace(d.RootFolderID) == "" {
		d.RootFolderID = RootFolderID
	}

	// Validate the credentials through the account endpoint.
	var info accountResp
	if err := d.requestJSON(ctx, http.MethodGet, "/api/v1/account", nil, nil, &info); err != nil {
		return fmt.Errorf("Filester: failed to validate api_key: %w", err)
	}
	return info.Err()
}

func (d *Filester) Drop(ctx context.Context) error {
	return nil
}

func (d *Filester) GetRoot(ctx context.Context) (model.Obj, error) {
	return &model.Object{
		ID:       d.rootFolderID(),
		Path:     "/",
		Name:     "root",
		IsFolder: true,
		Modified: d.GetStorage().Modified,
	}, nil
}

func (d *Filester) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	folder := d.folderIDOf(dir)
	parentPath := "/"
	if dir != nil && dir.GetPath() != "" {
		parentPath = dir.GetPath()
	}

	objs := make([]model.Obj, 0)

	// Files in the folder (paginated).
	for page := 1; ; page++ {
		var resp listFilesResp
		if err := d.requestJSON(ctx, http.MethodGet, "/api/v1/files", map[string]string{
			"folder":   folder,
			"page":     itoa(page),
			"per_page": itoa(filesPerPage),
		}, nil, &resp); err != nil {
			return nil, fmt.Errorf("Filester: failed to list files in %q: %w", folder, err)
		}
		if err := resp.Err(); err != nil {
			return nil, err
		}
		for _, f := range resp.Data {
			obj, err := f.object(parentPath)
			if err != nil {
				return nil, err
			}
			objs = append(objs, obj)
		}
		if len(resp.Data) < filesPerPage || page >= resp.Pagination.Pages {
			break
		}
		if page >= 1000 { // safety valve
			break
		}
	}

	// Sub-folders (the folder endpoint returns the whole tree).
	var folders foldersResp
	if err := d.requestJSON(ctx, http.MethodGet, "/api/v1/folders", nil, nil, &folders); err != nil {
		return nil, fmt.Errorf("Filester: failed to list folders: %w", err)
	}
	if err := folders.Err(); err != nil {
		return nil, err
	}
	for _, fo := range folders.Data {
		if !folderBelongsTo(fo, folder) {
			continue
		}
		obj, err := fo.object(parentPath)
		if err != nil {
			return nil, err
		}
		objs = append(objs, obj)
	}

	return objs, nil
}

func (d *Filester) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file == nil {
		return nil, fmt.Errorf("Filester: file is nil")
	}
	if file.IsDir() {
		return nil, fmt.Errorf("Filester: cannot download a folder")
	}
	slug := strings.TrimSpace(file.GetID())
	if slug == "" {
		return nil, fmt.Errorf("Filester: missing slug for %q", file.GetName())
	}

	var resp downloadTokenResp
	if err := d.requestDownload(ctx, slug, &resp); err != nil {
		return nil, fmt.Errorf("Filester: failed to get download token: %w", err)
	}

	server := strings.TrimRight(strings.TrimSpace(resp.Server), "/")
	fileName := strings.TrimSpace(resp.File)
	token := strings.TrimSpace(resp.Token)
	if !resp.Success || server == "" || fileName == "" || token == "" {
		msg := strings.TrimSpace(resp.Message)
		if msg == "" {
			msg = "incomplete download token response"
		}
		return nil, fmt.Errorf("Filester: %s", msg)
	}
	// Filester supports 302 redirects: hand the short-lived CDN URL to the
	// client. OpenList may still proxy it when web_proxy / down_proxy_url is set.
	downloadURL := fmt.Sprintf("%s/v2/%s?token=%s&download=true&n=%s",
		server, fileName, token, url.QueryEscape(resp.Name))
	return &model.Link{URL: downloadURL}, nil
}

// --- write operations ---
//
// MakeDir, Move, Remove and Put use the documented Filester REST API. There is
// no rename endpoint: the file/move and folder/move endpoints accept a "name"
// field but ignore it (verified live), so Rename is unsupported. There is no
// copy endpoint either, so Copy falls back to the framework's download+upload
// transfer.

func (d *Filester) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	name := strings.TrimSpace(dirName)
	if name == "" {
		return nil, fmt.Errorf("Filester: empty dir name")
	}
	parent := d.folderIDOf(parentDir)

	var resp createFolderResp
	if err := d.requestJSON(ctx, http.MethodPost, "/api/v1/folder", nil, map[string]any{
		"name":   name,
		"parent": parent,
	}, &resp); err != nil {
		return nil, fmt.Errorf("Filester: failed to create folder: %w", err)
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}

	id := strings.TrimSpace(resp.Data.Identifier)
	if id == "" {
		id = d.findChildFolderID(ctx, parent, name)
	}
	parentPath := "/"
	if parentDir != nil && parentDir.GetPath() != "" {
		parentPath = parentDir.GetPath()
	}
	return &model.Object{
		ID:       id,
		Path:     joinObjectPath(parentPath, name),
		Name:     name,
		IsFolder: true,
		Modified: time.Now(),
	}, nil
}

// findChildFolderID resolves a newly created (or existing) folder's identifier.
func (d *Filester) findChildFolderID(ctx context.Context, parent, name string) string {
	var resp foldersResp
	if err := d.requestJSON(ctx, http.MethodGet, "/api/v1/folders", nil, nil, &resp); err != nil {
		return ""
	}
	if resp.Err() != nil {
		return ""
	}
	for _, fo := range resp.Data {
		if strings.EqualFold(strings.TrimSpace(fo.Name), name) && folderBelongsTo(fo, parent) {
			return fo.ID
		}
	}
	return ""
}

func (d *Filester) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("Filester: src or dst is nil")
	}
	dst := d.folderIDOf(dstDir)

	var resp baseResp
	if srcObj.IsDir() {
		if err := d.requestJSON(ctx, http.MethodPost, "/api/v1/folder/move", nil, map[string]any{
			"folder": srcObj.GetID(),
			"parent": dst,
		}, &resp); err != nil {
			return nil, fmt.Errorf("Filester: failed to move folder: %w", err)
		}
	} else {
		if err := d.requestJSON(ctx, http.MethodPost, "/api/v1/file/move", nil, map[string]any{
			"file":   srcObj.GetID(),
			"folder": dst,
		}, &resp); err != nil {
			return nil, fmt.Errorf("Filester: failed to move file: %w", err)
		}
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}
	return &model.Object{
		ID:       srcObj.GetID(),
		Path:     joinObjectPath(dstDir.GetPath(), srcObj.GetName()),
		Name:     srcObj.GetName(),
		Size:     srcObj.GetSize(),
		Modified: srcObj.ModTime(),
		IsFolder: srcObj.IsDir(),
	}, nil
}

func (d *Filester) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	// The move endpoint was tried for renaming: POST /api/v1/file/move and
	// /api/v1/folder/move accept a "name" field but Filester ignores it (tested
	// with name, new_name, filename, rename, rename_to), and there is no
	// dedicated rename endpoint. Renaming is therefore unsupported.
	return nil, errs.NewErr(errs.NotImplement, "Filester: the provider API does not support renaming files or folders")
}

func (d *Filester) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	// Filester has no copy endpoint; let the framework fall back to a
	// list+download+upload copy.
	return nil, errs.NotImplement
}

func (d *Filester) Remove(ctx context.Context, obj model.Obj) error {
	if obj == nil {
		return fmt.Errorf("Filester: object is nil")
	}
	var resp deleteResp
	if obj.IsDir() {
		if err := d.requestJSON(ctx, http.MethodPost, "/folder/delete", nil, map[string]any{
			"identifiers": []string{obj.GetID()},
		}, &resp); err != nil {
			return fmt.Errorf("Filester: failed to delete folder: %w", err)
		}
	} else {
		if err := d.requestJSON(ctx, http.MethodPost, "/file/delete", nil, map[string]any{
			"identifiers": []string{obj.GetID()},
		}, &resp); err != nil {
			return fmt.Errorf("Filester: failed to delete file: %w", err)
		}
	}
	if err := resp.Err(); err != nil {
		return err
	}
	if resp.SuccessfulDeletes == 0 {
		return fmt.Errorf("Filester: delete did not remove %q", obj.GetName())
	}
	return nil
}

func (d *Filester) GetArchiveMeta(ctx context.Context, obj model.Obj, args model.ArchiveArgs) (model.ArchiveMeta, error) {
	return nil, errs.NotImplement
}

func (d *Filester) ListArchive(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *Filester) Extract(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) (*model.Link, error) {
	return nil, errs.NotImplement
}

func (d *Filester) ArchiveDecompress(ctx context.Context, srcObj, dstDir model.Obj, args model.ArchiveDecompressArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

var (
	_ driver.Driver       = (*Filester)(nil)
	_ driver.GetRooter    = (*Filester)(nil)
	_ driver.IRootId      = (*Addition)(nil)
	_ driver.MkdirResult  = (*Filester)(nil)
	_ driver.MoveResult   = (*Filester)(nil)
	_ driver.RenameResult = (*Filester)(nil)
	_ driver.CopyResult   = (*Filester)(nil)
	_ driver.Remove       = (*Filester)(nil)
	_ driver.PutResult    = (*Filester)(nil)
)
