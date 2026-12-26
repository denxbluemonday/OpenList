package koofr

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"net/url"
	stdpath "path"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	httpclient "github.com/koofr/go-httpclient"
	koofrclient "github.com/koofr/go-koofrclient"
)

type Koofr struct {
	model.Storage
	Addition

	client    *koofrclient.KoofrClient
	basicAuth string
}

func (d *Koofr) Config() driver.Config {
	return config
}

func (d *Koofr) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *Koofr) Init(ctx context.Context) error {
	if strings.TrimSpace(d.Endpoint) == "" {
		d.Endpoint = defaultEndpoint
	}
	d.Endpoint = strings.TrimRight(strings.TrimSpace(d.Endpoint), "/")
	if strings.TrimSpace(d.Username) == "" || d.Password == "" {
		return fmt.Errorf("username and password are required")
	}

	httpClient := httpclient.New()
	// Reuse the shared HTTP client so that proxy and TLS settings are honored.
	if base.HttpClient != nil {
		httpClient.Client = base.HttpClient
	}
	d.client = koofrclient.NewKoofrClientWithHTTPClient(d.Endpoint, httpClient)
	d.client.SetUserAgent(base.UserAgent)
	// Koofr uses HTTP Basic auth with an app password (same as rclone).
	d.basicAuth = "Basic " + base64.StdEncoding.EncodeToString([]byte(d.Username+":"+d.Password))
	d.client.HTTPClient.Headers.Set("Authorization", d.basicAuth)

	if strings.TrimSpace(d.MountID) == "" {
		mountID, err := d.primaryMountID()
		if err != nil {
			return err
		}
		d.MountID = mountID
	}

	d.RootFolderPath = utils.FixAndCleanPath(d.RootFolderPath)
	return nil
}

func (d *Koofr) primaryMountID() (string, error) {
	mounts, err := d.client.Mounts()
	if err != nil {
		return "", fmt.Errorf("failed to list Koofr mounts: %w", err)
	}
	for _, mount := range mounts {
		if mount.IsPrimary {
			return mount.Id, nil
		}
	}
	return "", fmt.Errorf("failed to find primary Koofr mount")
}

func (d *Koofr) Drop(ctx context.Context) error {
	return nil
}

func (d *Koofr) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	dirPath := d.getFullPath(dir)
	files, err := d.client.FilesList(d.MountID, dirPath)
	if err != nil {
		return nil, d.translateError(err)
	}
	return utils.SliceConvert(files, func(file koofrclient.FileInfo) (model.Obj, error) {
		return fileInfoToObj(file, dirPath), nil
	})
}

func (d *Koofr) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file.IsDir() {
		return nil, fmt.Errorf("cannot download a directory")
	}
	return &model.Link{
		URL: d.downloadURL(file.GetPath()),
		Header: http.Header{
			"Authorization": []string{d.basicAuth},
		},
	}, nil
}

// getFullPath returns the Koofr path (including the configured root) of obj.
func (d *Koofr) getFullPath(obj model.Obj) string {
	p := ""
	if obj != nil {
		p = obj.GetPath()
	}
	if strings.TrimSpace(p) == "" {
		p = d.RootFolderPath
	}
	return utils.FixAndCleanPath(p)
}

// downloadURL builds the Koofr content endpoint that streams a file.
// It mirrors koofrclient.FilesGetRange, which uses
// /content/api/v2/mounts/{mountID}/files/get?path=...
func (d *Koofr) downloadURL(filePath string) string {
	u := d.Endpoint + "/content/api/v2/mounts/" + url.PathEscape(d.MountID) + "/files/get"
	q := url.Values{}
	q.Set("path", utils.FixAndCleanPath(filePath))
	return u + "?" + q.Encode()
}

// translateError maps Koofr HTTP errors to OpenList errors.
func (d *Koofr) translateError(err error) error {
	switch e := err.(type) {
	case httpclient.InvalidStatusError:
		if e.Got == http.StatusNotFound {
			return errs.NewErr(errs.ObjectNotFound, "koofr: %s", strings.TrimSpace(e.Content))
		}
	}
	return err
}

func (d *Koofr) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	if parentDir == nil {
		return nil, fmt.Errorf("koofr: parent dir is nil")
	}
	name := strings.TrimSpace(dirName)
	if name == "" {
		return nil, fmt.Errorf("koofr: empty dir name")
	}
	// op.MakeDir already creates the ancestors, so only the leaf folder has to
	// be created here.
	if err := d.client.FilesNewFolder(d.MountID, d.getFullPath(parentDir), name); err != nil {
		// Koofr answers 400 Bad Request when the folder already exists.
		if isBadRequest(err) {
			return nil, errs.NewErr(errs.ObjectAlreadyExists, "koofr: folder already exists")
		}
		return nil, translateWriteError(err)
	}
	return d.statObj(d.childPath(parentDir, name), name, true), nil
}

func (d *Koofr) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("koofr: src or dst is nil")
	}
	src := d.getFullPath(srcObj)
	dst := d.childPath(dstDir, srcObj.GetName())
	if err := d.client.FilesMove(d.MountID, src, d.MountID, dst); err != nil {
		return nil, translateWriteError(err)
	}
	return d.statObj(dst, srcObj.GetName(), srcObj.IsDir()), nil
}

func (d *Koofr) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	if srcObj == nil {
		return nil, fmt.Errorf("koofr: src is nil")
	}
	name := strings.TrimSpace(newName)
	if name == "" {
		return nil, fmt.Errorf("koofr: empty new name")
	}
	src := d.getFullPath(srcObj)
	dst := utils.FixAndCleanPath(stdpath.Join(stdpath.Dir(src), name))
	if err := d.client.FilesMove(d.MountID, src, d.MountID, dst); err != nil {
		return nil, translateWriteError(err)
	}
	return d.statObj(dst, name, srcObj.IsDir()), nil
}

func (d *Koofr) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("koofr: src or dst is nil")
	}
	src := d.getFullPath(srcObj)
	dst := d.childPath(dstDir, srcObj.GetName())
	if err := d.client.FilesCopy(d.MountID, src, d.MountID, dst, d.copyOptions(srcObj.ModTime())); err != nil {
		return nil, translateWriteError(err)
	}
	return d.statObj(dst, srcObj.GetName(), srcObj.IsDir()), nil
}

func (d *Koofr) Remove(ctx context.Context, obj model.Obj) error {
	if obj == nil {
		return fmt.Errorf("koofr: object is nil")
	}
	// FilesDelete removes folders recursively, which matches op.Remove.
	return translateWriteError(d.client.FilesDelete(d.MountID, d.getFullPath(obj)))
}

func (d *Koofr) Put(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress) (model.Obj, error) {
	if stream == nil {
		return nil, fmt.Errorf("koofr: file stream is nil")
	}
	if dstDir == nil {
		return nil, fmt.Errorf("koofr: destination dir is nil")
	}
	name := strings.TrimSpace(stream.GetName())
	if name == "" {
		return nil, fmt.Errorf("koofr: empty file name")
	}
	if up == nil {
		up = func(float64) {}
	}
	dirPath := d.getFullPath(dstDir)
	// The reader wrapper adds progress reporting, upload rate limiting and
	// cancellation (the koofr client itself does not take a context here).
	reader := driver.NewLimitedUploadStream(ctx, &driver.ReaderUpdatingProgress{
		Reader:         stream,
		UpdateProgress: up,
	})
	info, err := d.client.FilesPutWithOptions(d.MountID, dirPath, name, reader, d.putOptions(stream.ModTime()))
	if err != nil {
		return nil, translateWriteError(err)
	}
	if info == nil {
		return nil, fmt.Errorf("koofr: upload returned an empty response")
	}
	if strings.TrimSpace(info.Name) == "" {
		info.Name = name
	}
	return fileInfoToObj(*info, dirPath), nil
}

var (
	_ driver.Driver       = (*Koofr)(nil)
	_ driver.MkdirResult  = (*Koofr)(nil)
	_ driver.MoveResult   = (*Koofr)(nil)
	_ driver.RenameResult = (*Koofr)(nil)
	_ driver.CopyResult   = (*Koofr)(nil)
	_ driver.Remove       = (*Koofr)(nil)
	_ driver.PutResult    = (*Koofr)(nil)
)
