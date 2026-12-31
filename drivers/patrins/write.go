package patrins

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	stdpath "path"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

// MakeDir creates a folder through POST /api/folders.
func (d *Patrins) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	name := strings.TrimSpace(dirName)
	if name == "" {
		return nil, fmt.Errorf("Patrins: empty dir name")
	}
	parentID, err := parseFolderID(parentDir)
	if err != nil {
		return nil, err
	}
	body := map[string]any{"name": name}
	if parentID != "" {
		body["parentId"] = parentID
	}

	var resp folderCreateResp
	if err := d.request(ctx, http.MethodPost, "/api/folders", nil, nil, body, &resp); err != nil {
		return nil, fmt.Errorf("Patrins: failed to create folder: %w", err)
	}
	id := strings.TrimSpace(resp.Folder.ID)
	if id == "" {
		return nil, fmt.Errorf("Patrins: create folder returned no id")
	}
	parentPath := "/"
	if parentDir != nil && parentDir.GetPath() != "" {
		parentPath = parentDir.GetPath()
	}
	modified := parsePatrinsTime(resp.Folder.createdTime())
	if modified.IsZero() {
		modified = time.Now()
	}
	return &model.Object{
		ID:       folderObjectID(id),
		Path:     joinObjectPath(parentPath, name),
		Name:     name,
		IsFolder: true,
		Modified: modified,
	}, nil
}

// Rename renames a file (PATCH /api/files/:id/rename) or a folder
// (PATCH /api/folders/:id).
func (d *Patrins) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	if srcObj == nil {
		return nil, fmt.Errorf("Patrins: src is nil")
	}
	name := strings.TrimSpace(newName)
	if name == "" {
		return nil, fmt.Errorf("Patrins: empty new name")
	}

	var resp renameResp
	if srcObj.IsDir() {
		id, err := parseFolderID(srcObj)
		if err != nil {
			return nil, err
		}
		if id == "" {
			return nil, fmt.Errorf("Patrins: cannot rename the root")
		}
		if err := d.request(ctx, http.MethodPatch, "/api/folders/"+url.PathEscape(id), nil, nil,
			map[string]any{"name": name}, &resp); err != nil {
			return nil, fmt.Errorf("Patrins: failed to rename folder: %w", err)
		}
	} else {
		id, err := fileIDOf(srcObj)
		if err != nil {
			return nil, err
		}
		if err := d.request(ctx, http.MethodPatch, "/api/files/"+url.PathEscape(id)+"/rename", nil, nil,
			map[string]any{"name": name}, &resp); err != nil {
			return nil, fmt.Errorf("Patrins: failed to rename file: %w", err)
		}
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

// Move moves a file (PATCH /api/files/:id/move) or a folder
// (PATCH /api/folders/:id/move) into dstDir. The destination root is passed as a
// null parent, which the API accepts.
func (d *Patrins) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("Patrins: src or dst is nil")
	}
	dstID, err := parseFolderID(dstDir)
	if err != nil {
		return nil, err
	}
	// A nil value is JSON-encoded as null, which the API interprets as the root.
	var parent any
	if dstID != "" {
		parent = dstID
	}

	if srcObj.IsDir() {
		srcID, err := parseFolderID(srcObj)
		if err != nil {
			return nil, err
		}
		if srcID == "" {
			return nil, fmt.Errorf("Patrins: cannot move the root")
		}
		if err := d.request(ctx, http.MethodPatch, "/api/folders/"+url.PathEscape(srcID)+"/move", nil, nil,
			map[string]any{"parentId": parent}, nil); err != nil {
			return nil, fmt.Errorf("Patrins: failed to move folder: %w", err)
		}
	} else {
		srcID, err := fileIDOf(srcObj)
		if err != nil {
			return nil, err
		}
		// The web client sends both keys; the API accepts either.
		body := map[string]any{"folderId": parent, "parentId": parent}
		if err := d.request(ctx, http.MethodPatch, "/api/files/"+url.PathEscape(srcID)+"/move", nil, nil,
			body, nil); err != nil {
			return nil, fmt.Errorf("Patrins: failed to move file: %w", err)
		}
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

// Remove moves a file (POST /api/files/:id/trash) or a folder and its contents
// (POST /api/folders/:id/trash) to the trash, where it stays recoverable for 7 days.
func (d *Patrins) Remove(ctx context.Context, obj model.Obj) error {
	if obj == nil {
		return fmt.Errorf("Patrins: obj is nil")
	}
	if obj.IsDir() {
		id, err := parseFolderID(obj)
		if err != nil {
			return err
		}
		if id == "" {
			return fmt.Errorf("Patrins: cannot remove the root")
		}
		if err := d.request(ctx, http.MethodPost, "/api/folders/"+url.PathEscape(id)+"/trash", nil, nil, nil, nil); err != nil {
			return fmt.Errorf("Patrins: failed to trash folder: %w", err)
		}
		return nil
	}
	id, err := fileIDOf(obj)
	if err != nil {
		return err
	}
	if err := d.request(ctx, http.MethodPost, "/api/files/"+url.PathEscape(id)+"/trash", nil, nil, nil, nil); err != nil {
		return fmt.Errorf("Patrins: failed to trash file: %w", err)
	}
	return nil
}

// Copy is not exposed by the provider API; let the framework fall back to a
// list+download+upload copy.
func (d *Patrins) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	return nil, errs.NotImplement
}

var (
	_ driver.MkdirResult  = (*Patrins)(nil)
	_ driver.RenameResult = (*Patrins)(nil)
	_ driver.MoveResult   = (*Patrins)(nil)
	_ driver.Remove       = (*Patrins)(nil)
	_ driver.CopyResult   = (*Patrins)(nil)
	_ driver.PutResult    = (*Patrins)(nil)
)
