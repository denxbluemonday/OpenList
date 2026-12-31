package dosya

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

type Dosya struct {
	model.Storage
	Addition

	// apiBaseURL overrides DefaultAPIBase. Only tests set it.
	apiBaseURL string
}

func (d *Dosya) Config() driver.Config {
	return config
}

func (d *Dosya) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *Dosya) Init(ctx context.Context) error {
	d.APIKey = strings.TrimSpace(d.APIKey)
	if d.APIKey == "" {
		return fmt.Errorf("Dosya: api_key is required")
	}
	d.WorkspaceID = strings.TrimSpace(d.WorkspaceID)
	d.RootFolderID = strings.TrimSpace(d.RootFolderID)

	if d.WorkspaceID == "" {
		if err := d.findWorkspace(ctx); err != nil {
			return err
		}
	}

	// Validate the credentials (and the pinned root folder, when one is set) by
	// listing the configured root.
	if _, _, err := d.listFilesAndFolders(ctx, d.RootFolderID); err != nil {
		return fmt.Errorf("Dosya: failed to validate credentials: %w", err)
	}
	return nil
}

func (d *Dosya) Drop(ctx context.Context) error {
	return nil
}

func (d *Dosya) GetRoot(ctx context.Context) (model.Obj, error) {
	return &model.Object{
		ID:       d.RootFolderID,
		Path:     "/",
		Name:     "root",
		IsFolder: true,
		Modified: d.GetStorage().Modified,
	}, nil
}

func (d *Dosya) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	folderID := ""
	dirPath := "/"
	if dir != nil {
		folderID = strings.TrimSpace(dir.GetID())
		if p := strings.TrimSpace(dir.GetPath()); p != "" {
			dirPath = p
		}
	}

	files, folders, err := d.listFilesAndFolders(ctx, folderID)
	if err != nil {
		return nil, fmt.Errorf("Dosya: failed to list %q: %w", dirPath, err)
	}

	objs := make([]model.Obj, 0, len(folders)+len(files))
	for _, folder := range folders {
		name := folder.Name
		if strings.TrimSpace(name) == "" {
			continue
		}
		objs = append(objs, &model.Object{
			ID:       strings.TrimSpace(folder.ID),
			Path:     joinObjectPath(dirPath, name),
			Name:     name,
			IsFolder: true,
			Modified: unixTime(folder.CreatedAt),
		})
	}
	for _, file := range files {
		name := file.Name
		if strings.TrimSpace(name) == "" {
			continue
		}
		obj := &model.Object{
			ID:       strings.TrimSpace(file.ID),
			Path:     joinObjectPath(dirPath, name),
			Name:     name,
			Size:     file.SizeBytes,
			Modified: modTimeOf(file),
		}
		// SHA-256 of the bytes. A multipart upload carries no server-side hash,
		// which the API reports as an empty content_hash.
		if h := strings.TrimSpace(file.ContentHash); h != "" {
			obj.HashInfo = utils.NewHashInfo(utils.SHA256, h)
		}
		objs = append(objs, obj)
	}
	return objs, nil
}

// listFilesAndFolders lists every file and folder of a directory. The API pages
// the files (the server picks the page size, so it can be smaller than the
// requested one) and repeats all folders on every page, so the files of all
// pages are gathered while the folders are taken from the first page only. An
// empty folderID addresses the workspace root.
func (d *Dosya) listFilesAndFolders(ctx context.Context, folderID string) ([]fileItem, []folderItem, error) {
	var files []fileItem
	var folders []folderItem
	for page := 1; ; page++ {
		query := map[string]string{
			"workspace_id": d.WorkspaceID,
			"per_page":     strconv.Itoa(listPageSize),
			"page":         strconv.Itoa(page),
			"sort":         "name",
			"dir":          "asc",
		}
		if folderID != "" {
			query["folder_id"] = folderID
		}

		var resp listResp
		if err := d.request(ctx, http.MethodGet, "/api/files", query, nil, &resp); err != nil {
			return nil, nil, err
		}
		if err := resp.Err("list files"); err != nil {
			return nil, nil, err
		}
		if page == 1 {
			folders = resp.Folders
		}
		files = append(files, resp.Files...)

		// Stop on the last page, on an empty page (a server that under-reports
		// total_pages) or at the safety valve.
		if page >= resp.Pagination.TotalPages || len(resp.Files) == 0 || page >= maxListPages {
			return files, folders, nil
		}
	}
}

func (d *Dosya) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file == nil {
		return nil, fmt.Errorf("Dosya: file is nil")
	}
	if file.IsDir() {
		return nil, fmt.Errorf("Dosya: cannot download a folder")
	}
	id := strings.TrimSpace(file.GetID())
	if id == "" {
		return nil, fmt.Errorf("Dosya: missing file id for %q", file.GetName())
	}

	downloadURL, err := d.downloadURL(ctx, id)
	if err != nil {
		return nil, fmt.Errorf("Dosya: failed to get download link: %w", err)
	}
	// The API answers with a presigned storage URL, so hand it to the client
	// and let OpenList 302-redirect there. OpenList may still proxy it when
	// web_proxy / down_proxy_url is set. The URL is signed for a few minutes
	// only, so its lifetime is passed on to the link cache.
	return &model.Link{URL: downloadURL, Expiration: linkExpiration(downloadURL)}, nil
}

// downloadURL resolves the presigned download URL behind
// GET /api/files/:id/download, which answers 302 with the signed storage URL in
// Location. The redirect is deliberately not followed: the signed URL carries
// its own credentials and the storage backend rejects a request that also has
// the API key, and the Location is what OpenList needs anyway.
func (d *Dosya) downloadURL(ctx context.Context, fileID string) (string, error) {
	res, err := d.send(ctx, base.NoRedirectClient, http.MethodGet,
		"/api/files/"+url.PathEscape(fileID)+"/download", nil, nil, nil, nil)
	if err != nil {
		return "", err
	}
	if location := strings.TrimSpace(res.Header().Get("Location")); location != "" {
		return location, nil
	}
	if !res.IsSuccess() {
		return "", decodeAPIError(res)
	}
	return "", fmt.Errorf("Dosya: no download URL in the redirect response")
}

// GetDetails reports the workspace storage usage (GET /api/workspaces/:id).
func (d *Dosya) GetDetails(ctx context.Context) (*model.StorageDetails, error) {
	var resp workspaceInfoResp
	if err := d.request(ctx, http.MethodGet, "/api/workspaces/"+url.PathEscape(d.WorkspaceID), nil, nil, &resp); err != nil {
		return nil, err
	}
	if err := resp.Err("get workspace info"); err != nil {
		return nil, err
	}
	return &model.StorageDetails{
		DiskUsage: model.DiskUsage{
			TotalSpace: resp.Storage.Total,
			UsedSpace:  resp.Storage.Used,
		},
	}, nil
}

// --- write operations ---

func (d *Dosya) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	name := strings.TrimSpace(dirName)
	if name == "" {
		return nil, fmt.Errorf("Dosya: empty dir name")
	}
	parentID, parentPath := dirRef(parentDir)

	resp, err := d.createFolder(ctx, name, parentID)
	if err != nil {
		return nil, fmt.Errorf("Dosya: failed to create folder: %w", err)
	}
	return &model.Object{
		ID:       strings.TrimSpace(resp.Folder.ID),
		Path:     joinObjectPath(parentPath, name),
		Name:     name,
		IsFolder: true,
		Modified: time.Now(),
	}, nil
}

func (d *Dosya) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("Dosya: src or dst is nil")
	}
	id := strings.TrimSpace(srcObj.GetID())
	if id == "" {
		return nil, fmt.Errorf("Dosya: missing id for %q", srcObj.GetName())
	}
	dstID, dstPath := dirRef(dstDir)

	var err error
	if srcObj.IsDir() {
		err = d.moveFolder(ctx, id, dstID)
	} else {
		err = d.moveFile(ctx, id, dstID)
	}
	if err != nil {
		return nil, fmt.Errorf("Dosya: failed to move %q: %w", srcObj.GetName(), err)
	}
	return &model.Object{
		ID:       id,
		Path:     joinObjectPath(dstPath, srcObj.GetName()),
		Name:     srcObj.GetName(),
		Size:     srcObj.GetSize(),
		Modified: srcObj.ModTime(),
		IsFolder: srcObj.IsDir(),
	}, nil
}

func (d *Dosya) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	if srcObj == nil {
		return nil, fmt.Errorf("Dosya: src is nil")
	}
	name := strings.TrimSpace(newName)
	if name == "" {
		return nil, fmt.Errorf("Dosya: empty new name")
	}
	id := strings.TrimSpace(srcObj.GetID())
	if id == "" {
		return nil, fmt.Errorf("Dosya: missing id for %q", srcObj.GetName())
	}

	var err error
	if srcObj.IsDir() {
		err = d.renameFolder(ctx, id, name)
	} else {
		err = d.renameFile(ctx, id, name)
	}
	if err != nil {
		return nil, fmt.Errorf("Dosya: failed to rename %q: %w", srcObj.GetName(), err)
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

// Copy copies a file. The provider has no folder copy endpoint, so copying a
// folder returns errs.NotImplement and the framework falls back to a
// download+upload copy.
func (d *Dosya) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("Dosya: src or dst is nil")
	}
	if srcObj.IsDir() {
		return nil, errs.NotImplement
	}
	id := strings.TrimSpace(srcObj.GetID())
	if id == "" {
		return nil, fmt.Errorf("Dosya: missing file id for %q", srcObj.GetName())
	}
	dstID, dstPath := dirRef(dstDir)

	resp, err := d.copyFile(ctx, id, dstID, srcObj.GetName())
	if err != nil {
		return nil, fmt.Errorf("Dosya: failed to copy %q: %w", srcObj.GetName(), err)
	}
	newID := strings.TrimSpace(resp.FileID)
	if newID == "" {
		return nil, fmt.Errorf("Dosya: copy of %q returned no file id", srcObj.GetName())
	}
	newName := resp.Name
	if strings.TrimSpace(newName) == "" {
		newName = srcObj.GetName()
	}
	// A server-side copy is byte-identical to the source, so the copy keeps the
	// source's modification time and hash.
	return &model.Object{
		ID:       newID,
		Path:     joinObjectPath(dstPath, newName),
		Name:     newName,
		Size:     srcObj.GetSize(),
		Modified: srcObj.ModTime(),
		IsFolder: false,
		HashInfo: srcObj.GetHash(),
	}, nil
}

// Remove deletes a file, or a folder together with everything in it (the
// provider purges a folder recursively).
func (d *Dosya) Remove(ctx context.Context, obj model.Obj) error {
	if obj == nil {
		return fmt.Errorf("Dosya: object is nil")
	}
	id := strings.TrimSpace(obj.GetID())
	if id == "" {
		return fmt.Errorf("Dosya: missing id for %q", obj.GetName())
	}
	if obj.IsDir() {
		if err := d.deleteFolder(ctx, id); err != nil {
			return fmt.Errorf("Dosya: failed to delete folder %q: %w", obj.GetName(), err)
		}
		return nil
	}
	if err := d.deleteFile(ctx, id); err != nil {
		return fmt.Errorf("Dosya: failed to delete file %q: %w", obj.GetName(), err)
	}
	return nil
}

var (
	_ driver.Driver       = (*Dosya)(nil)
	_ driver.GetRooter    = (*Dosya)(nil)
	_ driver.IRootId      = (*Addition)(nil)
	_ driver.WithDetails  = (*Dosya)(nil)
	_ driver.MkdirResult  = (*Dosya)(nil)
	_ driver.MoveResult   = (*Dosya)(nil)
	_ driver.RenameResult = (*Dosya)(nil)
	_ driver.CopyResult   = (*Dosya)(nil)
	_ driver.Remove       = (*Dosya)(nil)
	_ driver.PutResult    = (*Dosya)(nil)
)
