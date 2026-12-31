package pixeldrain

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

type Pixeldrain struct {
	model.Storage
	Addition
}

func (d *Pixeldrain) Config() driver.Config {
	return config
}

func (d *Pixeldrain) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *Pixeldrain) Init(ctx context.Context) error {
	d.APIKey = strings.TrimSpace(d.APIKey)
	if d.APIKey == "" {
		return fmt.Errorf("Pixeldrain: api_key is required")
	}
	// Validate the key through the account endpoint.
	var u user
	if err := d.apiGet(ctx, "/user", &u); err != nil {
		return fmt.Errorf("Pixeldrain: failed to validate API key: %w", err)
	}
	return nil
}

func (d *Pixeldrain) Drop(ctx context.Context) error {
	return nil
}

func (d *Pixeldrain) GetRoot(ctx context.Context) (model.Obj, error) {
	return &model.Object{
		ID:       "",
		Path:     "/",
		Name:     "root",
		IsFolder: true,
		Modified: d.GetStorage().Modified,
	}, nil
}

// List returns the flat account listing. The free-tier product has no
// directories, so the root holds every file and any sub-directory is empty.
func (d *Pixeldrain) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	if dir != nil && strings.TrimSpace(dir.GetID()) != "" {
		// No folders exist in the flat model: sub-directories are always empty.
		return nil, nil
	}
	var resp userFilesResp
	if err := d.apiGet(ctx, "/user/files", &resp); err != nil {
		return nil, err
	}
	objs := make([]model.Obj, 0, len(resp.Files))
	for _, f := range resp.Files {
		if strings.TrimSpace(f.ID) == "" || strings.TrimSpace(f.Name) == "" {
			continue
		}
		objs = append(objs, objectFromFile(f, "/"))
	}
	return objs, nil
}

// Link returns the public download URL and lets OpenList 302 the client to it.
// The URL is range-capable and does not require an API key, so none is sent.
func (d *Pixeldrain) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file == nil {
		return nil, fmt.Errorf("Pixeldrain: file is nil")
	}
	if file.IsDir() {
		return nil, fmt.Errorf("Pixeldrain: cannot download a directory")
	}
	id := strings.TrimSpace(file.GetID())
	if id == "" {
		return nil, fmt.Errorf("Pixeldrain: missing file id for %q", file.GetName())
	}
	return &model.Link{URL: downloadBase + "/api/file/" + url.PathEscape(id) + "?download"}, nil
}

// --- write operations ---
//
// The free-tier API supports uploading (PUT /file/{name}) and deleting
// (DELETE /file/{id}) files. It has no rename/move/copy and no directories, so
// the remaining write operations are stubs.

func (d *Pixeldrain) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *Pixeldrain) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *Pixeldrain) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *Pixeldrain) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	return nil, errs.NotImplement
}

// Remove deletes a file via DELETE /file/{id}. The flat model has no
// directories, so removing a directory is not supported.
func (d *Pixeldrain) Remove(ctx context.Context, obj model.Obj) error {
	if obj == nil {
		return fmt.Errorf("Pixeldrain: object is nil")
	}
	if obj.IsDir() {
		return fmt.Errorf("Pixeldrain: cannot remove a directory")
	}
	id := strings.TrimSpace(obj.GetID())
	if id == "" {
		return fmt.Errorf("Pixeldrain: missing file id for %q", obj.GetName())
	}
	var resp apiError
	if err := d.apiRequest(ctx, http.MethodDelete, "/file/"+url.PathEscape(id), nil, -1, &resp); err != nil {
		return fmt.Errorf("Pixeldrain: failed to delete %q: %w", obj.GetName(), err)
	}
	return resp.Err()
}

// Put uploads a file with PUT /file/{name} (raw request body). The new file
// lands in the flat account root; directories are not part of this model.
func (d *Pixeldrain) Put(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress) (model.Obj, error) {
	if stream == nil {
		return nil, fmt.Errorf("Pixeldrain: file stream is nil")
	}
	name := strings.TrimSpace(stream.GetName())
	if name == "" {
		return nil, fmt.Errorf("Pixeldrain: empty file name")
	}
	if up == nil {
		up = func(float64) {}
	}

	size := stream.GetSize()
	if size < 0 {
		if _, err := stream.CacheFullAndWriter(nil, nil); err != nil {
			return nil, fmt.Errorf("Pixeldrain: failed to cache stream: %w", err)
		}
		size = stream.GetSize()
		if size < 0 {
			return nil, fmt.Errorf("Pixeldrain: failed to determine stream size")
		}
	}

	// Wraps the stream with upload progress reporting, cancellation and rate
	// limiting.
	reader := driver.NewLimitedUploadStream(ctx, &driver.ReaderUpdatingProgress{
		Reader:         stream,
		UpdateProgress: up,
	})

	var resp uploadResp
	if err := d.apiRequest(ctx, http.MethodPut, "/file/"+url.PathEscape(name), reader, size, &resp); err != nil {
		return nil, fmt.Errorf("Pixeldrain: failed to upload %q: %w", name, err)
	}
	// PUT /file/{name} returns the file info without a top-level "success"
	// field (unlike most endpoints); real errors surface as HTTP >= 400 and
	// are already handled above. A missing id is the failure signal here.
	id := strings.TrimSpace(resp.ID)
	if id == "" {
		if err := resp.apiError.Err(); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("Pixeldrain: upload returned no file id")
	}
	outName := strings.TrimSpace(resp.Name)
	if outName == "" {
		outName = name
	}
	outSize := resp.Size
	if outSize <= 0 {
		outSize = size
	}
	dstPath := "/"
	if dstDir != nil && dstDir.GetPath() != "" {
		dstPath = dstDir.GetPath()
	}
	modified := resp.DateUpload
	if modified.IsZero() {
		modified = time.Now()
	}
	return &model.Object{
		ID:       id,
		Path:     joinObjectPath(dstPath, outName),
		Name:     outName,
		Size:     outSize,
		Modified: modified,
		Ctime:    modified,
		IsFolder: false,
	}, nil
}

func (d *Pixeldrain) GetArchiveMeta(ctx context.Context, obj model.Obj, args model.ArchiveArgs) (model.ArchiveMeta, error) {
	return nil, errs.NotImplement
}

func (d *Pixeldrain) ListArchive(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *Pixeldrain) Extract(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) (*model.Link, error) {
	return nil, errs.NotImplement
}

func (d *Pixeldrain) ArchiveDecompress(ctx context.Context, srcObj, dstDir model.Obj, args model.ArchiveDecompressArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

var (
	_ driver.Driver       = (*Pixeldrain)(nil)
	_ driver.GetRooter    = (*Pixeldrain)(nil)
	_ driver.MkdirResult  = (*Pixeldrain)(nil)
	_ driver.MoveResult   = (*Pixeldrain)(nil)
	_ driver.RenameResult = (*Pixeldrain)(nil)
	_ driver.CopyResult   = (*Pixeldrain)(nil)
	_ driver.Remove       = (*Pixeldrain)(nil)
	_ driver.PutResult    = (*Pixeldrain)(nil)
)
