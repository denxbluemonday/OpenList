package pcloud_v2

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	stdpath "path"
	"strconv"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/go-resty/resty/v2"
)

type PCloudV2 struct {
	model.Storage
	Addition
	apiHost string
}

func (d *PCloudV2) Config() driver.Config {
	return config
}

func (d *PCloudV2) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *PCloudV2) Init(ctx context.Context) error {
	if strings.TrimSpace(d.RootFolderID) == "" {
		d.RootFolderID = "0"
	}
	if numericID(d.RootFolderID) == "" {
		return fmt.Errorf("invalid root_folder_id %q", d.RootFolderID)
	}
	host, err := d.discoverAPIHost()
	if err != nil {
		return err
	}
	d.apiHost = host

	// pCloud access tokens are long-lived, so either the OAuth access token or
	// the legacy browser token must be present.
	if strings.TrimSpace(d.AccessToken) == "" && strings.TrimSpace(d.AuthCode) == "" {
		return fmt.Errorf("either access_token or auth_code is required")
	}

	// Validate the credentials.
	var userInfo UserInfoResp
	if _, err := d.request(ctx, http.MethodGet, d.apiURL("/userinfo"), func(req *resty.Request) {
		req.SetResult(&userInfo)
	}); err != nil {
		return err
	}
	return userInfo.Err()
}

func (d *PCloudV2) Drop(ctx context.Context) error {
	return nil
}

func (d *PCloudV2) GetRoot(ctx context.Context) (model.Obj, error) {
	rootID := normalizeFolderID(d.RootFolderID)
	if rootID == "" {
		rootID = "d0"
	}
	return &model.Object{
		ID:       rootID,
		Path:     "/",
		Name:     "root",
		IsFolder: true,
		Modified: d.GetStorage().Modified,
	}, nil
}

func (d *PCloudV2) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	folderID := d.RootFolderID
	if dir != nil && dir.GetID() != "" {
		folderID = dir.GetID()
	}
	numericFolderID := numericID(folderID)
	if numericFolderID == "" {
		return nil, fmt.Errorf("invalid folder id %q", folderID)
	}

	var resp ListFolderResp
	if _, err := d.request(ctx, http.MethodGet, d.apiURL("/listfolder"), func(req *resty.Request) {
		req.SetQueryParam("folderid", numericFolderID).
			SetQueryParam("recursive", "0").
			SetQueryParam("iconformat", "id").
			SetQueryParam("getkey", "1").
			SetQueryParam("getpublicfolderlink", "1").
			SetResult(&resp)
	}); err != nil {
		return nil, fmt.Errorf("failed to list pCloud folder %s: %w", folderID, err)
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}
	if resp.Metadata == nil {
		return []model.Obj{}, nil
	}

	parentPath := ""
	if dir != nil {
		parentPath = dir.GetPath()
	}
	objs := make([]model.Obj, 0, len(resp.Metadata.Contents))
	for _, item := range resp.Metadata.Contents {
		obj, err := item.Object(parentPath)
		if err != nil {
			return nil, err
		}
		objs = append(objs, obj)
	}
	return objs, nil
}

func (d *PCloudV2) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file == nil {
		return nil, fmt.Errorf("file is nil")
	}
	fileID := numericID(file.GetID())
	if fileID == "" {
		return nil, fmt.Errorf("invalid file id %q", file.GetID())
	}

	// Jika DownProxyUrl (External Worker) diisi di UI AList, delegasikan /getfilelink ke Worker
	if strings.TrimSpace(d.DownProxyURL) != "" {
		values := url.Values{}
		values.Set("fileid", fileID)
		values.Set("forcedownload", "1")
		if strings.TrimSpace(d.AccessToken) != "" {
			values.Set("access_token", d.AccessToken)
		} else {
			values.Set("auth", d.AuthCode)
		}
		return &model.Link{
			URL: d.apiURL("/getfilelink") + "?" + values.Encode(),
			Header: http.Header{
				"Accept":     []string{"application/json"},
				"Origin":     []string{pcloudOrigin},
				"Referer":    []string{pcloudReferer},
				"User-Agent": []string{d.userAgent()},
			},
		}, nil
	}

	// Jika DownProxyUrl kosong (Native Proxy /p/* atau akses lokal), eksekusi langsung di Go
	var resp GetFileLinkResp
	if _, err := d.request(ctx, http.MethodGet, d.apiURL("/getfilelink"), func(req *resty.Request) {
		req.SetQueryParam("fileid", fileID).
			SetQueryParam("forcedownload", "1").
			SetResult(&resp)
	}); err != nil {
		return nil, fmt.Errorf("failed to get pCloud download link: %w", err)
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}
	if len(resp.Hosts) == 0 {
		return nil, fmt.Errorf("pCloud getfilelink returned no hosts")
	}
	host := strings.TrimSpace(resp.Hosts[0])
	if host == "" {
		return nil, fmt.Errorf("pCloud getfilelink returned an empty host")
	}
	path := resp.Path
	if path == "" {
		return nil, fmt.Errorf("pCloud getfilelink returned an empty path")
	}
	if !strings.HasPrefix(path, "/") {
		path = "/" + path
	}

	return &model.Link{URL: "https://" + host + path}, nil
}

func (d *PCloudV2) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	if parentDir == nil {
		return nil, fmt.Errorf("pcloud: parent dir is nil")
	}
	name := strings.TrimSpace(dirName)
	if name == "" {
		return nil, fmt.Errorf("pcloud: empty dir name")
	}
	parentID := numericID(parentDir.GetID())
	if parentID == "" {
		return nil, fmt.Errorf("pcloud: invalid parent folder id %q", parentDir.GetID())
	}
	var resp ItemResp
	if _, err := d.request(ctx, http.MethodGet, d.apiURL("/createfolder"), func(req *resty.Request) {
		req.SetQueryParam("name", name).
			SetQueryParam("folderid", parentID).
			SetResult(&resp)
	}); err != nil {
		return nil, err
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}
	if resp.Metadata == nil {
		return nil, fmt.Errorf("pcloud: createfolder returned no metadata")
	}
	return resp.Metadata.Object(parentDir.GetPath())
}

func (d *PCloudV2) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("pcloud: src or dst is nil")
	}
	id := numericID(srcObj.GetID())
	dstID := numericID(dstDir.GetID())
	if id == "" || dstID == "" {
		return nil, fmt.Errorf("pcloud: invalid id (src=%q dst=%q)", srcObj.GetID(), dstDir.GetID())
	}
	endpoint := "/renamefile"
	if srcObj.IsDir() {
		endpoint = "/renamefolder"
	}
	var resp ItemResp
	if _, err := d.request(ctx, http.MethodGet, d.apiURL(endpoint), func(req *resty.Request) {
		if srcObj.IsDir() {
			req.SetQueryParam("folderid", id)
		} else {
			req.SetQueryParam("fileid", id)
		}
		req.SetQueryParam("tofolderid", dstID).
			SetQueryParam("toname", srcObj.GetName()).
			SetResult(&resp)
	}); err != nil {
		return nil, err
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}
	if resp.Metadata == nil {
		return nil, fmt.Errorf("pcloud: move returned no metadata")
	}
	return resp.Metadata.Object(dstDir.GetPath())
}

func (d *PCloudV2) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	if srcObj == nil {
		return nil, fmt.Errorf("pcloud: src is nil")
	}
	name := strings.TrimSpace(newName)
	if name == "" {
		return nil, fmt.Errorf("pcloud: empty new name")
	}
	id := numericID(srcObj.GetID())
	if id == "" {
		return nil, fmt.Errorf("pcloud: invalid id %q", srcObj.GetID())
	}
	endpoint := "/renamefile"
	if srcObj.IsDir() {
		endpoint = "/renamefolder"
	}
	var resp ItemResp
	if _, err := d.request(ctx, http.MethodGet, d.apiURL(endpoint), func(req *resty.Request) {
		if srcObj.IsDir() {
			req.SetQueryParam("folderid", id)
		} else {
			req.SetQueryParam("fileid", id)
		}
		req.SetQueryParam("toname", name).SetResult(&resp)
	}); err != nil {
		return nil, err
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}
	if resp.Metadata == nil {
		return nil, fmt.Errorf("pcloud: rename returned no metadata")
	}
	return resp.Metadata.Object(stdpath.Dir(srcObj.GetPath()))
}

func (d *PCloudV2) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("pcloud: src or dst is nil")
	}
	id := numericID(srcObj.GetID())
	dstID := numericID(dstDir.GetID())
	if id == "" || dstID == "" {
		return nil, fmt.Errorf("pcloud: invalid id (src=%q dst=%q)", srcObj.GetID(), dstDir.GetID())
	}
	endpoint := "/copyfile"
	if srcObj.IsDir() {
		endpoint = "/copyfolder"
	}
	var resp ItemResp
	if _, err := d.request(ctx, http.MethodGet, d.apiURL(endpoint), func(req *resty.Request) {
		if srcObj.IsDir() {
			req.SetQueryParam("folderid", id)
		} else {
			req.SetQueryParam("fileid", id)
		}
		req.SetQueryParam("tofolderid", dstID).SetQueryParam("toname", srcObj.GetName())
		if !srcObj.IsDir() && !srcObj.ModTime().IsZero() {
			req.SetQueryParam("mtime", strconv.FormatInt(srcObj.ModTime().Unix(), 10))
		}
		req.SetResult(&resp)
	}); err != nil {
		return nil, err
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}
	if resp.Metadata == nil {
		return nil, fmt.Errorf("pcloud: copy returned no metadata")
	}
	return resp.Metadata.Object(dstDir.GetPath())
}

func (d *PCloudV2) Remove(ctx context.Context, obj model.Obj) error {
	if obj == nil {
		return fmt.Errorf("pcloud: object is nil")
	}
	id := numericID(obj.GetID())
	if id == "" {
		return fmt.Errorf("pcloud: invalid id %q", obj.GetID())
	}
	endpoint := "/deletefile"
	param := "fileid"
	if obj.IsDir() {
		// deletefolderrecursive matches op.Remove, which removes folders with
		// their contents.
		endpoint = "/deletefolderrecursive"
		param = "folderid"
	}
	var resp APIError
	if _, err := d.request(ctx, http.MethodGet, d.apiURL(endpoint), func(req *resty.Request) {
		req.SetQueryParam(param, id).SetResult(&resp)
	}); err != nil {
		return err
	}
	return resp.Err()
}

func (d *PCloudV2) GetArchiveMeta(ctx context.Context, obj model.Obj, args model.ArchiveArgs) (model.ArchiveMeta, error) {
	return nil, errs.NotImplement
}

func (d *PCloudV2) ListArchive(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *PCloudV2) Extract(ctx context.Context, obj model.Obj, args model.ArchiveInnerArgs) (*model.Link, error) {
	return nil, errs.NotImplement
}

func (d *PCloudV2) ArchiveDecompress(ctx context.Context, srcObj, dstDir model.Obj, args model.ArchiveDecompressArgs) ([]model.Obj, error) {
	return nil, errs.NotImplement
}

var (
	_ driver.Driver                  = (*PCloudV2)(nil)
	_ driver.GetRooter               = (*PCloudV2)(nil)
	_ driver.MkdirResult             = (*PCloudV2)(nil)
	_ driver.MoveResult              = (*PCloudV2)(nil)
	_ driver.RenameResult            = (*PCloudV2)(nil)
	_ driver.CopyResult              = (*PCloudV2)(nil)
	_ driver.Remove                  = (*PCloudV2)(nil)
	_ driver.PutResult               = (*PCloudV2)(nil)
	_ driver.ArchiveReader           = (*PCloudV2)(nil)
	_ driver.ArchiveDecompressResult = (*PCloudV2)(nil)
)
