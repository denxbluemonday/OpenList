package box

import (
	"context"
	"fmt"
	"net/http"
	"path"
	"strings"
	"sync"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/go-resty/resty/v2"
)

type Box struct {
	model.Storage
	Addition

	// tokenMu serialises OAuth2 token refreshes, which invalidate the previous
	// (single use) refresh token.
	tokenMu sync.Mutex
}

func (d *Box) Config() driver.Config {
	return config
}

func (d *Box) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *Box) Init(ctx context.Context) error {
	if strings.TrimSpace(d.RootFolderID) == "" {
		d.RootFolderID = defaultRootID
	}
	// Refresh upfront when no cached access token is available, so that a bad
	// refresh token is reported while initializing the storage.
	if strings.TrimSpace(d.AccessToken) == "" {
		if err := d.refreshToken(); err != nil {
			return err
		}
	}
	// Validate the credentials; request() refreshes the token on a 401.
	_, err := d.request(ctx, http.MethodGet, apiBaseURL+"/users/me", func(req *resty.Request) {
		req.SetQueryParam("fields", "id,name")
	})
	return err
}

func (d *Box) Drop(ctx context.Context) error {
	return nil
}

func (d *Box) GetRoot(ctx context.Context) (model.Obj, error) {
	return &model.Object{
		ID:       d.GetRootId(),
		Path:     "/",
		Name:     "root",
		IsFolder: true,
		Modified: d.GetStorage().Modified,
	}, nil
}

func (d *Box) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	folderID := d.GetRootId()
	parentPath := "/"
	if dir != nil {
		if id := strings.TrimSpace(dir.GetID()); id != "" {
			folderID = id
		}
		if p := dir.GetPath(); p != "" {
			parentPath = p
		}
	}

	items, err := d.getFolderItems(ctx, folderID)
	if err != nil {
		return nil, err
	}

	objs := make([]model.Obj, 0, len(items))
	for _, item := range items {
		switch item.Type {
		case itemTypeFolder, itemTypeFile:
			objs = append(objs, boxItemToObj(item, parentPath))
		case itemTypeWebLink:
			// Box web links are not real files, skip them.
		default:
			// Skip any other unsupported entry type.
		}
	}
	return objs, nil
}

func (d *Box) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file == nil {
		return nil, fmt.Errorf("box: file is nil")
	}
	fileID := strings.TrimSpace(file.GetID())
	if fileID == "" {
		return nil, fmt.Errorf("box: empty file id")
	}
	downloadURL, err := d.downloadURL(ctx, fileID)
	if err != nil {
		return nil, err
	}
	return &model.Link{URL: downloadURL}, nil
}

func (d *Box) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	if parentDir == nil {
		return nil, fmt.Errorf("box: parent dir is nil")
	}
	name := strings.TrimSpace(dirName)
	if name == "" {
		return nil, fmt.Errorf("box: empty dir name")
	}
	item, err := d.createFolder(ctx, parentDir.GetID(), name)
	if err != nil {
		return nil, err
	}
	return boxItemToObj(*item, parentDir.GetPath()), nil
}

func (d *Box) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("box: src or dst is nil")
	}
	item, err := d.moveItem(ctx, srcObj.GetID(), srcObj.IsDir(), srcObj.GetName(), dstDir.GetID())
	if err != nil {
		return nil, err
	}
	return boxItemToObj(*item, dstDir.GetPath()), nil
}

func (d *Box) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	if srcObj == nil {
		return nil, fmt.Errorf("box: src is nil")
	}
	name := strings.TrimSpace(newName)
	if name == "" {
		return nil, fmt.Errorf("box: empty new name")
	}
	// Sending only the name keeps the current parent folder, so the item is
	// renamed in place.
	item, err := d.moveItem(ctx, srcObj.GetID(), srcObj.IsDir(), name, "")
	if err != nil {
		return nil, err
	}
	return boxItemToObj(*item, path.Dir(srcObj.GetPath())), nil
}

func (d *Box) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("box: src or dst is nil")
	}
	item, err := d.copyItem(ctx, srcObj.GetID(), srcObj.IsDir(), srcObj.GetName(), dstDir.GetID())
	if err != nil {
		return nil, err
	}
	return boxItemToObj(*item, dstDir.GetPath()), nil
}

func (d *Box) Remove(ctx context.Context, obj model.Obj) error {
	if obj == nil {
		return fmt.Errorf("box: object is nil")
	}
	return d.deleteItem(ctx, obj.GetID(), obj.IsDir())
}

func (d *Box) Put(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress) (model.Obj, error) {
	if stream == nil {
		return nil, fmt.Errorf("box: file stream is nil")
	}
	if dstDir == nil {
		return nil, fmt.Errorf("box: destination dir is nil")
	}
	name := strings.TrimSpace(stream.GetName())
	if name == "" {
		return nil, fmt.Errorf("box: empty file name")
	}
	if up == nil {
		up = func(float64) {}
	}

	size := stream.GetSize()
	if size < 0 {
		// Chunked uploads need the exact size, so cache unknown length streams
		// (tmp file / memory) before uploading. CacheFullAndWriter updates the
		// size reported by the stream.
		if _, err := stream.CacheFullAndWriter(nil, nil); err != nil {
			return nil, fmt.Errorf("box: failed to cache stream: %w", err)
		}
		size = stream.GetSize()
		if size < 0 {
			return nil, fmt.Errorf("box: failed to determine stream size")
		}
	}

	versionID := ""
	if exist := stream.GetExist(); exist != nil {
		versionID = exist.GetID()
	}

	if size > d.GetUploadCutoff() {
		return d.uploadChunked(ctx, dstDir, stream, up, versionID, size)
	}
	return d.uploadSimple(ctx, dstDir, stream, up, versionID, size)
}

var (
	_ driver.Driver       = (*Box)(nil)
	_ driver.GetRooter    = (*Box)(nil)
	_ driver.MkdirResult  = (*Box)(nil)
	_ driver.MoveResult   = (*Box)(nil)
	_ driver.RenameResult = (*Box)(nil)
	_ driver.CopyResult   = (*Box)(nil)
	_ driver.Remove       = (*Box)(nil)
	_ driver.PutResult    = (*Box)(nil)
)
