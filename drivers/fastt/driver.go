// Authentication and its limits (all verified live against the burner account):
//
//   - The API key (addition "api_key", sent as "Authorization: Bearer fst_...")
//     is required and is enough to list files and folders, resolve download
//     links, upload (tus) and delete FILES (DELETE /api/v1/files/<code>).
//
//   - The public API cannot create folders, move, rename or delete something
//     else than a file: those routes simply do not exist there. They live on
//     the website as session routes, so the driver also logs in with the
//     account email ("username") and "password". The session lasts about two
//     hours; the driver logs in lazily and re-logs in once when it expires.
//     When username/password are not set, mkdir, move, rename and deleting a
//     folder fail with a clear error while everything the API key covers keeps
//     working, so the mount still works read-only plus upload/file-delete.
//
//   - The website routes address objects by their numeric database id, not by
//     the share code, so the driver looks a file's id up through the dashboard
//     search ("GET /files?q=<name>"). That is one extra request per move/rename.
//
//   - Copy has no route on either side, so Copy returns errs.NotImplement and
//     the framework falls back to a download+upload copy.
package fastt

import (
	"context"
	"fmt"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

type Fastt struct {
	model.Storage
	Addition

	webOnce  sync.Once
	webCli   *http.Client
	webMu    sync.Mutex
	loggedIn bool
}

// newSessionClient builds an HTTP client with a cookie jar that keeps the
// website session. Redirects are not followed so they can be inspected.
func newSessionClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	return &http.Client{
		Jar:           jar,
		Timeout:       60 * time.Second,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (d *Fastt) Config() driver.Config {
	return config
}

func (d *Fastt) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *Fastt) Init(ctx context.Context) error {
	d.APIKey = strings.TrimSpace(d.APIKey)
	if d.APIKey == "" {
		return fmt.Errorf("Fastt: api_key is required")
	}
	// Validate the key by fetching the account.
	var me meResp
	if err := d.request(ctx, http.MethodGet, "/me", nil, nil, &me); err != nil {
		return fmt.Errorf("Fastt: failed to validate api_key: %w", err)
	}
	return nil
}

func (d *Fastt) Drop(ctx context.Context) error {
	return nil
}

func (d *Fastt) GetRoot(ctx context.Context) (model.Obj, error) {
	return &model.Object{
		ID:       "",
		Path:     "/",
		Name:     "root",
		IsFolder: true,
		Modified: d.GetStorage().Modified,
	}, nil
}

// List returns the children of a directory. The account root (id "") lists
// top-level folders plus top-level files; a folder (numeric id) lists its
// sub-folders and files, both filtered from the flat API listings.
func (d *Fastt) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	dirPath := "/"
	folderID := ""
	if dir != nil {
		if p := dir.GetPath(); p != "" {
			dirPath = p
		}
		folderID = strings.TrimSpace(dir.GetID())
	}

	folders, err := d.listFolders(ctx)
	if err != nil {
		return nil, fmt.Errorf("Fastt: failed to list folders: %w", err)
	}
	files, err := d.listFiles(ctx, folderID)
	if err != nil {
		return nil, fmt.Errorf("Fastt: failed to list files: %w", err)
	}

	objs := make([]model.Obj, 0, len(folders)+len(files))
	for _, f := range folders {
		if !childOf(f.ParentID, folderID) {
			continue
		}
		objs = append(objs, folderToObj(f, dirPath))
	}
	for _, f := range files {
		objs = append(objs, fileToObj(f, dirPath))
	}
	return objs, nil
}

func (d *Fastt) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file == nil {
		return nil, fmt.Errorf("Fastt: file is nil")
	}
	if file.IsDir() {
		return nil, fmt.Errorf("Fastt: cannot download a folder")
	}
	code := strings.TrimSpace(file.GetID())
	if code == "" {
		return nil, fmt.Errorf("Fastt: missing file code for %q", file.GetName())
	}
	streamURL, err := d.resolveDownloadURL(ctx, code)
	if err != nil {
		return nil, err
	}
	if streamURL == "" {
		return nil, fmt.Errorf("Fastt: no downloadable URL found for %q", file.GetName())
	}
	// Fastt serves a direct, range-capable URL: hand it to the client via 302.
	// OpenList may still proxy it when web_proxy / down_proxy_url is set.
	return &model.Link{URL: streamURL}, nil
}

// --- write operations ---

// MakeDir creates a folder through the website route "POST /folders".
func (d *Fastt) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	name := strings.TrimSpace(dirName)
	if name == "" {
		return nil, fmt.Errorf("Fastt: empty dir name")
	}
	parentID := ""
	if parentDir != nil {
		parentID = strings.TrimSpace(parentDir.GetID())
	}
	payload := map[string]any{"name": name, "parent_id": nil}
	if parentID != "" {
		id, err := strconv.ParseInt(parentID, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("Fastt: invalid parent folder id %q", parentID)
		}
		payload["parent_id"] = id
	}
	status, location, raw, err := d.webRequest(ctx, http.MethodPost, "/folders", payload)
	if err != nil {
		return nil, err
	}
	if !webSuccess(status, location) {
		return nil, webError("create folder", status, raw)
	}
	// Resolve the new folder's id (best effort; the framework re-lists anyway).
	newID, err := d.folderIDByName(ctx, name, parentID)
	if err != nil {
		newID = ""
	}
	parentPath := "/"
	if parentDir != nil && parentDir.GetPath() != "" {
		parentPath = parentDir.GetPath()
	}
	return &model.Object{
		ID:       newID,
		Path:     joinObjectPath(parentPath, name),
		Name:     name,
		IsFolder: true,
		Modified: time.Now(),
	}, nil
}

// Move moves a file or folder through the website route "POST /files/move".
// The website identifies files by their numeric database id, so a file's id is
// looked up first.
func (d *Fastt) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("Fastt: src or dst is nil")
	}
	payload := map[string]any{"target_id": nil, "file_ids": []int64{}, "folder_ids": []int64{}}
	if dstID := strings.TrimSpace(dstDir.GetID()); dstID != "" {
		id, err := strconv.ParseInt(dstID, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("Fastt: invalid destination folder id %q", dstID)
		}
		payload["target_id"] = id
	}
	if srcObj.IsDir() {
		id, err := strconv.ParseInt(strings.TrimSpace(srcObj.GetID()), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("Fastt: invalid folder id for %q", srcObj.GetName())
		}
		payload["folder_ids"] = []int64{id}
	} else {
		id, err := d.fileNumericID(ctx, strings.TrimSpace(srcObj.GetID()), srcObj.GetName())
		if err != nil {
			return nil, err
		}
		payload["file_ids"] = []int64{id}
	}
	status, location, raw, err := d.webRequest(ctx, http.MethodPost, "/files/move", payload)
	if err != nil {
		return nil, err
	}
	if !webSuccess(status, location) {
		return nil, webError("move", status, raw)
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

// Rename renames a folder ("PATCH /folders/<id>") or a file
// ("PATCH /files/<id>", numeric id). The website has no rename API.
func (d *Fastt) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	if srcObj == nil {
		return nil, fmt.Errorf("Fastt: src is nil")
	}
	name := strings.TrimSpace(newName)
	if name == "" {
		return nil, fmt.Errorf("Fastt: empty new name")
	}
	var path string
	if srcObj.IsDir() {
		path = "/folders/" + url.PathEscape(strings.TrimSpace(srcObj.GetID()))
	} else {
		id, err := d.fileNumericID(ctx, strings.TrimSpace(srcObj.GetID()), srcObj.GetName())
		if err != nil {
			return nil, err
		}
		path = "/files/" + strconv.FormatInt(id, 10)
	}
	status, location, raw, err := d.webRequest(ctx, http.MethodPatch, path, map[string]any{"name": name})
	if err != nil {
		return nil, err
	}
	if !webSuccess(status, location) {
		return nil, webError("rename", status, raw)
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

// Copy is not supported: the website has no copy route, so the framework falls
// back to a download+upload copy.
func (d *Fastt) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	return nil, errs.NotImplement
}

// Remove deletes a file through the JSON API (DELETE /files/<code>) or a folder
// through the website route "POST /files/delete" (the API cannot delete
// folders).
func (d *Fastt) Remove(ctx context.Context, obj model.Obj) error {
	if obj == nil {
		return fmt.Errorf("Fastt: object is nil")
	}
	if obj.IsDir() {
		id, err := strconv.ParseInt(strings.TrimSpace(obj.GetID()), 10, 64)
		if err != nil {
			return fmt.Errorf("Fastt: invalid folder id for %q", obj.GetName())
		}
		status, location, raw, err := d.webRequest(ctx, http.MethodPost, "/files/delete", map[string]any{
			"file_ids":   []int64{},
			"folder_ids": []int64{id},
		})
		if err != nil {
			return err
		}
		if !webSuccess(status, location) {
			return webError("delete folder", status, raw)
		}
		return nil
	}
	code := strings.TrimSpace(obj.GetID())
	if code == "" {
		return fmt.Errorf("Fastt: missing file code for %q", obj.GetName())
	}
	var resp deleteResp
	if err := d.request(ctx, http.MethodDelete, "/files/"+url.PathEscape(code), nil, nil, &resp); err != nil {
		return fmt.Errorf("Fastt: failed to delete %q: %w", obj.GetName(), err)
	}
	if !resp.Deleted {
		return fmt.Errorf("Fastt: delete of %q did not succeed", obj.GetName())
	}
	return nil
}

// childOf reports whether a folder's parent_id matches the requested folderID
// ("" means the top level, i.e. parent_id is null).
func childOf(parentID *int64, folderID string) bool {
	if folderID == "" {
		return parentID == nil
	}
	if parentID == nil {
		return false
	}
	return strconv.FormatInt(*parentID, 10) == folderID
}

func folderToObj(f folderEntry, parentPath string) model.Obj {
	name := strings.TrimSpace(f.Name)
	return &model.Object{
		ID:       strconv.FormatInt(f.ID, 10),
		Path:     joinObjectPath(parentPath, name),
		Name:     name,
		IsFolder: true,
	}
}

func fileToObj(f fileEntry, parentPath string) model.Obj {
	name := strings.TrimSpace(f.Name)
	return &model.Object{
		ID:       strings.TrimSpace(f.Code),
		Path:     joinObjectPath(parentPath, name),
		Name:     name,
		Size:     f.Size,
		Modified: parseTime(f.CreatedAt),
		IsFolder: false,
	}
}

var (
	_ driver.Driver       = (*Fastt)(nil)
	_ driver.GetRooter    = (*Fastt)(nil)
	_ driver.MkdirResult  = (*Fastt)(nil)
	_ driver.MoveResult   = (*Fastt)(nil)
	_ driver.RenameResult = (*Fastt)(nil)
	_ driver.CopyResult   = (*Fastt)(nil)
	_ driver.Remove       = (*Fastt)(nil)
	_ driver.PutResult    = (*Fastt)(nil)
)
