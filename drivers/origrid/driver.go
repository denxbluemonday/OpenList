package origrid

import (
	"context"
	"fmt"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

type Origrid struct {
	model.Storage
	Addition

	// apiBaseURL overrides DefaultAPIBase. Only tests set it.
	apiBaseURL string
}

func (d *Origrid) Config() driver.Config {
	return config
}

func (d *Origrid) GetAddition() driver.Additional {
	return &d.Addition
}

// Init validates the API key by listing the account: GET /api/v1/files answers
// 401 with {"message":"Invalid API key."} for a bad key.
func (d *Origrid) Init(ctx context.Context) error {
	d.APIKey = strings.TrimSpace(d.APIKey)
	if d.APIKey == "" {
		return fmt.Errorf("Origrid: api_key is required")
	}
	if _, err := d.listFiles(ctx); err != nil {
		if msg := apiErrorMessage(err); msg != "" {
			return fmt.Errorf("Origrid: failed to validate api_key: %s", msg)
		}
		return fmt.Errorf("Origrid: failed to validate api_key: %w", err)
	}
	return nil
}

func (d *Origrid) Drop(ctx context.Context) error {
	return nil
}

// GetRoot returns the flat account root. The account has no folders, so the
// root holds every file.
func (d *Origrid) GetRoot(ctx context.Context) (model.Obj, error) {
	return &model.Object{
		ID:       "",
		Path:     "/",
		Name:     "root",
		IsFolder: true,
		Modified: d.GetStorage().Modified,
	}, nil
}

// List returns the flat account listing. There are no directories, so the root
// holds every file and any sub-directory is empty.
//
// The API reports each file's public page as url "/d/<id>", i.e. the page code
// is the file id, which is what Link hands to the download flow.
func (d *Origrid) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	if dir != nil && strings.TrimSpace(dir.GetID()) != "" {
		return nil, nil
	}
	files, err := d.listFiles(ctx)
	if err != nil {
		return nil, fmt.Errorf("Origrid: failed to list files: %w", err)
	}

	objs := make([]model.Obj, 0, len(files))
	for _, f := range files {
		id := strings.TrimSpace(f.ID)
		name := f.Name
		if id == "" || strings.TrimSpace(name) == "" {
			continue
		}
		// An upload session that was never completed is listed as "uploading"
		// and has no content yet; hide it until the upload finishes.
		if strings.EqualFold(strings.TrimSpace(f.Status), "uploading") {
			continue
		}
		obj := &model.Object{
			ID:       id,
			Path:     joinObjectPath("/", name),
			Name:     name,
			Size:     f.Size,
			Modified: parseTime(f.CreatedAt),
			IsFolder: false,
		}
		// The API reports the file's SHA-256; it is the hash of the stored bytes.
		if h := strings.TrimSpace(f.SHA256); h != "" {
			obj.HashInfo = utils.NewHashInfo(utils.SHA256, h)
		}
		objs = append(objs, obj)
	}
	return objs, nil
}

// Link resolves the file through the origrid.io download page flow and hands
// the resulting presigned R2 URL to OpenList. Because OnlyProxy is false,
// OpenList serves it with an HTTP 302 redirect; the native proxy and the
// external Download Proxy URL (down_proxy_url) stay available too.
func (d *Origrid) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file == nil {
		return nil, fmt.Errorf("Origrid: file is nil")
	}
	if file.IsDir() {
		return nil, fmt.Errorf("Origrid: cannot download a folder")
	}
	code := strings.TrimSpace(file.GetID())
	if code == "" {
		return nil, fmt.Errorf("Origrid: missing file id for %q", file.GetName())
	}

	resolved, err := d.resolveDownload(ctx, code)
	if err != nil {
		return nil, err
	}
	// The page token is regenerated per request, so the resolved URL is only
	// cached briefly (same TTL as the RemoteUrlTreeCustom driver).
	ttl := linkTTL
	return &model.Link{URL: resolved, Expiration: &ttl}, nil
}

// --- write operations ---
//
// The account is flat: files are uploaded into the root and removed by id.
// There is no folder, rename, move or copy endpoint, so those operations stay
// unimplemented and the framework falls back where it can.

func (d *Origrid) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *Origrid) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *Origrid) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *Origrid) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	return nil, errs.NotImplement
}

// Remove deletes a file (DELETE /api/v1/files/:id, answered with
// {"deleted":true}). The account has no folders, so a directory is not
// removable.
func (d *Origrid) Remove(ctx context.Context, obj model.Obj) error {
	if obj == nil {
		return fmt.Errorf("Origrid: object is nil")
	}
	if obj.IsDir() {
		return errs.NotImplement
	}
	id := strings.TrimSpace(obj.GetID())
	if id == "" {
		return fmt.Errorf("Origrid: missing id for %q", obj.GetName())
	}
	if err := d.deleteFile(ctx, id); err != nil {
		return fmt.Errorf("Origrid: failed to delete %q: %w", obj.GetName(), err)
	}
	return nil
}

var (
	_ driver.Driver       = (*Origrid)(nil)
	_ driver.GetRooter    = (*Origrid)(nil)
	_ driver.MkdirResult  = (*Origrid)(nil)
	_ driver.MoveResult   = (*Origrid)(nil)
	_ driver.RenameResult = (*Origrid)(nil)
	_ driver.CopyResult   = (*Origrid)(nil)
	_ driver.Remove       = (*Origrid)(nil)
	_ driver.PutResult    = (*Origrid)(nil)
)
