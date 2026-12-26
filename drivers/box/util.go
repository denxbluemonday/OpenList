package box

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/go-resty/resty/v2"
)

const (
	apiBaseURL       = "https://api.box.com/2.0"
	oauth2TokenURL   = "https://api.box.com/oauth2/token"
	defaultListLimit = 1000
	// fields requested for every folder entry.
	itemFields = "id,type,name,size,sha1,modified_at,created_at"
)

// refreshToken exchanges the (single use) refresh token for a new access token.
//
// Box rotates the refresh token on every use: the response carries both a new
// access_token and a new refresh_token, and the previous refresh token becomes
// invalid immediately. The new refresh token therefore always has to be
// persisted with op.MustSaveDriverStorage, otherwise the storage is left with a
// dead token after a restart. tokenMu serialises the exchange so that
// concurrent requests only refresh once.
func (d *Box) refreshToken() error {
	d.tokenMu.Lock()
	defer d.tokenMu.Unlock()

	if strings.TrimSpace(d.ClientID) == "" {
		return fmt.Errorf("box: empty ClientID")
	}
	if strings.TrimSpace(d.RefreshToken) == "" {
		return fmt.Errorf("box: empty RefreshToken")
	}

	form := map[string]string{
		"grant_type":    "refresh_token",
		"client_id":     d.ClientID,
		"refresh_token": d.RefreshToken,
	}
	if d.ClientSecret != "" {
		form["client_secret"] = d.ClientSecret
	}

	var resp TokenResponse
	var e ErrorResponse
	res, err := base.RestyClient.R().
		SetFormData(form).
		SetResult(&resp).
		SetError(&e).
		Post(oauth2TokenURL)
	if err != nil {
		return err
	}
	if res.IsError() {
		if err := e.Err(); err != nil {
			return fmt.Errorf("box: failed to refresh token: %w", err)
		}
		return fmt.Errorf("box: failed to refresh token: %s", res.String())
	}
	if resp.AccessToken == "" {
		return errs.EmptyToken
	}
	d.AccessToken = resp.AccessToken
	if resp.RefreshToken != "" {
		d.RefreshToken = resp.RefreshToken
	}
	op.MustSaveDriverStorage(d)
	return nil
}

// request performs an authenticated request against the Box API. When the API
// replies with 401 Unauthorized it refreshes the access token once and retries
// the request.
func (d *Box) request(ctx context.Context, method, rawURL string, callback base.ReqCallback, noRetry ...bool) ([]byte, error) {
	req := base.RestyClient.R().SetContext(ctx)
	req.SetHeader("Authorization", "Bearer "+d.AccessToken)
	if callback != nil {
		callback(req)
	}
	var e ErrorResponse
	req.SetError(&e)
	res, err := req.Execute(method, rawURL)
	if err != nil {
		return nil, err
	}
	if res.StatusCode() == http.StatusUnauthorized && !utils.IsBool(noRetry...) {
		if err = d.refreshToken(); err != nil {
			return nil, err
		}
		return d.request(ctx, method, rawURL, callback, true)
	}
	if res.IsError() {
		if err := e.Err(); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("box: unexpected status %d: %s", res.StatusCode(), strings.TrimSpace(res.String()))
	}
	return res.Body(), nil
}

// getFolderItems lists every entry of a Box folder, following the offset based
// pagination until all entries have been collected.
func (d *Box) getFolderItems(ctx context.Context, folderID string) ([]BoxItem, error) {
	folderID = strings.TrimSpace(folderID)
	if folderID == "" {
		folderID = defaultRootID
	}
	endpoint := fmt.Sprintf("%s/folders/%s/items", apiBaseURL, url.PathEscape(folderID))

	var items []BoxItem
	offset := int64(0)
	for {
		var resp BoxFolderItemsResponse
		_, err := d.request(ctx, http.MethodGet, endpoint, func(req *resty.Request) {
			req.SetQueryParams(map[string]string{
				"fields": itemFields,
				"limit":  strconv.Itoa(defaultListLimit),
				"offset": strconv.FormatInt(offset, 10),
			})
			req.SetResult(&resp)
		})
		if err != nil {
			return nil, err
		}
		items = append(items, resp.Entries...)
		if len(resp.Entries) == 0 {
			break
		}
		offset += int64(len(resp.Entries))
		if resp.TotalCount > 0 && offset >= resp.TotalCount {
			break
		}
		if len(resp.Entries) < defaultListLimit {
			break
		}
	}
	return items, nil
}

// downloadURL asks Box for the direct download URL of a file.
//
// Box replies to GET /files/{id}/content with a 302 redirect whose Location
// header points at a short lived dl.boxcloud.com URL. That URL already carries
// a temporary token in its query string, so it can be handed to the browser or
// worker directly and needs no Authorization header. Redirects must therefore
// not be followed so that the Location header can be captured.
func (d *Box) downloadURL(ctx context.Context, fileID string) (string, error) {
	endpoint := fmt.Sprintf("%s/files/%s/content", apiBaseURL, url.PathEscape(strings.TrimSpace(fileID)))
	for attempt := 0; ; attempt++ {
		res, err := base.NoRedirectClient.R().
			SetContext(ctx).
			SetHeader("Authorization", "Bearer "+d.AccessToken).
			Get(endpoint)
		if err != nil {
			return "", err
		}
		if loc := strings.TrimSpace(res.Header().Get("Location")); loc != "" {
			return loc, nil
		}
		if res.StatusCode() == http.StatusUnauthorized && attempt == 0 {
			if err := d.refreshToken(); err != nil {
				return "", err
			}
			continue
		}
		var e ErrorResponse
		if err := utils.Json.Unmarshal(res.Body(), &e); err == nil && e.Message != "" {
			return "", fmt.Errorf("box: %s", e.Message)
		}
		return "", fmt.Errorf("box: unexpected status %d when requesting download url for file %s", res.StatusCode(), fileID)
	}
}

// createFolder creates a folder under parentID and returns the created item.
func (d *Box) createFolder(ctx context.Context, parentID, name string) (*BoxItem, error) {
	body := CreateFolder{Name: name, Parent: Parent{ID: parentID}}
	var item BoxItem
	_, err := d.request(ctx, http.MethodPost, apiBaseURL+"/folders", func(req *resty.Request) {
		req.SetQueryParam("fields", itemFields)
		req.SetBody(body)
		req.SetResult(&item)
	})
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(item.ID) == "" {
		return nil, fmt.Errorf("box: folder creation returned an empty id")
	}
	return &item, nil
}

// deleteItem removes a file or folder. Folders are deleted recursively so that
// Remove behaves like the rest of the OpenList drivers.
func (d *Box) deleteItem(ctx context.Context, id string, isDir bool) error {
	itemID := strings.TrimSpace(id)
	if itemID == "" {
		return fmt.Errorf("box: empty item id")
	}
	endpoint := fmt.Sprintf("%s/files/%s", apiBaseURL, url.PathEscape(itemID))
	if isDir {
		endpoint = fmt.Sprintf("%s/folders/%s?recursive=true", apiBaseURL, url.PathEscape(itemID))
	}
	_, err := d.request(ctx, http.MethodDelete, endpoint, nil)
	return err
}

// moveItem renames and/or moves an item. name is the new item name and
// parentID the new parent folder. An empty name keeps the current name and an
// empty parentID keeps the current parent, so a rename only sends the name.
func (d *Box) moveItem(ctx context.Context, id string, isDir bool, name, parentID string) (*BoxItem, error) {
	itemID := strings.TrimSpace(id)
	if itemID == "" {
		return nil, fmt.Errorf("box: empty item id")
	}
	endpoint := fmt.Sprintf("%s/files/%s", apiBaseURL, url.PathEscape(itemID))
	if isDir {
		endpoint = fmt.Sprintf("%s/folders/%s", apiBaseURL, url.PathEscape(itemID))
	}
	body := UpdateMove{Name: name}
	if strings.TrimSpace(parentID) != "" {
		body.Parent = &Parent{ID: parentID}
	}
	var item BoxItem
	_, err := d.request(ctx, http.MethodPut, endpoint, func(req *resty.Request) {
		req.SetQueryParam("fields", itemFields)
		req.SetBody(body)
		req.SetResult(&item)
	})
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(item.ID) == "" {
		return nil, fmt.Errorf("box: move returned an empty id")
	}
	return &item, nil
}

// copyItem creates a server side copy of a file or folder inside parentID.
func (d *Box) copyItem(ctx context.Context, id string, isDir bool, name, parentID string) (*BoxItem, error) {
	itemID := strings.TrimSpace(id)
	if itemID == "" {
		return nil, fmt.Errorf("box: empty item id")
	}
	endpoint := fmt.Sprintf("%s/files/%s/copy", apiBaseURL, url.PathEscape(itemID))
	if isDir {
		endpoint = fmt.Sprintf("%s/folders/%s/copy", apiBaseURL, url.PathEscape(itemID))
	}
	body := CopyItem{Name: name, Parent: Parent{ID: parentID}}
	var item BoxItem
	_, err := d.request(ctx, http.MethodPost, endpoint, func(req *resty.Request) {
		req.SetQueryParam("fields", itemFields)
		req.SetBody(body)
		req.SetResult(&item)
	})
	if err != nil {
		return nil, err
	}
	if strings.TrimSpace(item.ID) == "" {
		return nil, fmt.Errorf("box: copy returned an empty id")
	}
	return &item, nil
}

// boxItemToObj converts a Box API item into a model.Obj. parentPath is the path
// of the directory the item lives in, used to build the full object path.
func boxItemToObj(item BoxItem, parentPath string) model.Obj {
	obj := &model.Object{
		ID:       item.ID,
		Name:     item.Name,
		Path:     joinObjectPath(parentPath, item.Name),
		Size:     item.Size,
		Modified: item.ModifiedAt,
		Ctime:    item.CreatedAt,
		IsFolder: item.Type == itemTypeFolder,
	}
	if !obj.IsFolder && item.SHA1 != "" {
		obj.HashInfo = utils.NewHashInfo(utils.SHA1, item.SHA1)
	}
	return obj
}

// joinObjectPath joins a parent path with a child name.
func joinObjectPath(parent, name string) string {
	switch {
	case parent == "":
		return ""
	case parent == "/":
		return "/" + name
	default:
		return strings.TrimSuffix(parent, "/") + "/" + name
	}
}
