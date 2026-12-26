package icedrive

import (
	"context"
	"fmt"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

type Icedrive struct {
	model.Storage
	Addition
}

func (d *Icedrive) Config() driver.Config {
	return config
}

func (d *Icedrive) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *Icedrive) Init(ctx context.Context) error {
	if strings.TrimSpace(d.Token) == "" {
		return fmt.Errorf("token is required")
	}
	if strings.TrimSpace(d.UserAgent) == "" {
		return fmt.Errorf("user_agent is required")
	}
	if _, err := d.rootFolderID(); err != nil {
		return err
	}
	return nil
}

func (d *Icedrive) Drop(ctx context.Context) error {
	return nil
}

func (d *Icedrive) GetRoot(ctx context.Context) (model.Obj, error) {
	rootID, err := d.rootFolderID()
	if err != nil {
		return nil, err
	}
	return &model.Object{
		ID:       rootID,
		Path:     "/",
		Name:     "root",
		IsFolder: true,
		Modified: d.GetStorage().Modified,
	}, nil
}

func (d *Icedrive) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	folderID, err := d.rootFolderID()
	if err != nil {
		return nil, err
	}
	if dir != nil && dir.GetID() != "" {
		folderID, err = folderIDFromObjID(dir.GetID())
		if err != nil {
			return nil, err
		}
	}

	var resp CollectionResp
	httpResp, err := d.newRequest().
		SetContext(ctx).
		SetQueryParam("type", "cloud").
		SetQueryParam("folderId", folderID).
		SetResult(&resp).
		Get(webappAPIBaseURL + "/collection")
	if err != nil {
		return nil, fmt.Errorf("failed to list icedrive folder %s: %w", folderID, err)
	}
	if err := checkHTTPResponse(httpResp); err != nil {
		return nil, err
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}

	parentPath := "/"
	if dir != nil && dir.GetPath() != "" {
		parentPath = dir.GetPath()
	}
	objs := make([]model.Obj, 0, len(resp.Data))
	for _, item := range resp.Data {
		obj, err := item.Object(parentPath)
		if err != nil {
			return nil, err
		}
		objs = append(objs, obj)
	}
	return objs, nil
}

func (d *Icedrive) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file == nil {
		return nil, fmt.Errorf("file is nil")
	}
	fileID, err := fileIDFromObjID(file.GetID())
	if err != nil {
		return nil, err
	}

	var resp DownloadMultiResp
	httpResp, err := d.newRequest().
		SetContext(ctx).
		SetQueryParam("items", fileID).
		SetQueryParam("crypto", "false").
		SetResult(&resp).
		Get(webappAPIBaseURL + "/download-multi")
	if err != nil {
		return nil, fmt.Errorf("failed to get icedrive download link: %w", err)
	}
	if err := checkHTTPResponse(httpResp); err != nil {
		return nil, err
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}
	if len(resp.URLs) == 0 {
		return nil, fmt.Errorf("icedrive download-multi returned no urls")
	}
	url := strings.TrimSpace(resp.URLs[0].URL)
	if url == "" {
		return nil, fmt.Errorf("icedrive download-multi returned an empty url")
	}
	return &model.Link{URL: url}, nil
}

func (d *Icedrive) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	if parentDir == nil {
		return nil, fmt.Errorf("parent directory is nil")
	}
	dirName = strings.TrimSpace(dirName)
	if dirName == "" {
		return nil, fmt.Errorf("directory name is required")
	}
	parentID, err := folderNumericID(parentDir.GetID())
	if err != nil {
		return nil, err
	}

	var resp CreateFolderResp
	httpResp, err := d.newRequest().
		SetContext(ctx).
		SetMultipartFormData(map[string]string{
			"request":  "folder-create",
			"type":     "folder-create",
			"parentId": parentID,
			"filename": dirName,
		}).
		SetResult(&resp).
		Post(webappAPIBaseURL + "/folder-create")
	if err != nil {
		return nil, fmt.Errorf("failed to create icedrive folder %q: %w", dirName, err)
	}
	if err := checkHTTPResponse(httpResp); err != nil {
		return nil, err
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}
	return resp.Object(parentDir.GetPath())
}

func (d *Icedrive) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil {
		return nil, fmt.Errorf("source object is nil")
	}
	if dstDir == nil {
		return nil, fmt.Errorf("destination directory is nil")
	}
	items, err := objUID(srcObj)
	if err != nil {
		return nil, err
	}
	folderID, err := folderNumericID(dstDir.GetID())
	if err != nil {
		return nil, err
	}

	var resp APIResponse
	httpResp, err := d.newRequest().
		SetContext(ctx).
		SetMultipartFormData(map[string]string{
			"request":  "move",
			"items":    items,
			"folderId": folderID,
		}).
		SetResult(&resp).
		Post(webappAPIBaseURL + "/move")
	if err != nil {
		return nil, fmt.Errorf("failed to move icedrive object %q: %w", srcObj.GetName(), err)
	}
	if err := checkHTTPResponse(httpResp); err != nil {
		return nil, err
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}
	return movedObject(srcObj, dstDir), nil
}

func (d *Icedrive) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	if srcObj == nil {
		return nil, fmt.Errorf("source object is nil")
	}
	newName = strings.TrimSpace(newName)
	if newName == "" {
		return nil, fmt.Errorf("new name is required")
	}

	var (
		endpoint string
		form     map[string]string
	)
	if srcObj.IsDir() {
		id, err := folderIDFromObjID(srcObj.GetID())
		if err != nil {
			return nil, err
		}
		endpoint = "/folder-rename"
		form = map[string]string{
			"request":  "folder-rename",
			"filename": newName,
			"id":       id,
		}
	} else {
		id, err := fileIDFromObjID(srcObj.GetID())
		if err != nil {
			return nil, err
		}
		endpoint = "/file-rename"
		// OpenList passes the full new file name, so keep_ext is disabled to
		// avoid Icedrive re-appending the original extension.
		form = map[string]string{
			"request":  "file-rename",
			"filename": newName,
			"id":       id,
			"keep_ext": "false",
		}
	}

	var resp RenameResp
	httpResp, err := d.newRequest().
		SetContext(ctx).
		SetMultipartFormData(form).
		SetResult(&resp).
		Post(webappAPIBaseURL + endpoint)
	if err != nil {
		return nil, fmt.Errorf("failed to rename icedrive object %q: %w", srcObj.GetName(), err)
	}
	if err := checkHTTPResponse(httpResp); err != nil {
		return nil, err
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}

	finalName := strings.TrimSpace(resp.Filename)
	if finalName == "" {
		finalName = strings.TrimSpace(resp.Name)
	}
	if finalName == "" {
		finalName = newName
	}
	return renamedObject(srcObj, finalName), nil
}

func (d *Icedrive) Remove(ctx context.Context, obj model.Obj) error {
	if obj == nil {
		return fmt.Errorf("object is nil")
	}
	items, err := objUID(obj)
	if err != nil {
		return err
	}

	var resp APIResponse
	httpResp, err := d.newRequest().
		SetContext(ctx).
		SetMultipartFormData(map[string]string{
			"request": "trash-add",
			"items":   items,
		}).
		SetResult(&resp).
		Post(webappAPIBaseURL + "/trash-add")
	if err != nil {
		return fmt.Errorf("failed to remove icedrive object %q: %w", obj.GetName(), err)
	}
	if err := checkHTTPResponse(httpResp); err != nil {
		return err
	}
	return resp.Err()
}

func (d *Icedrive) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	// Icedrive exposes no server-side copy endpoint (the web app has no copy
	// action either), so copy is intentionally not implemented.
	return nil, errs.NotImplement
}
