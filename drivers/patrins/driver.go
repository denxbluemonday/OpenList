// TURNSTILE WARNING (file download)
//
// A download link is obtained from POST /api/download/<id>/token. Two conditions
// must both hold for that call to succeed:
//
//  1. The request must carry a "Referer" header pointing at the file page
//     ("<apiBase>/f/<id>"). Link sets this unconditionally. Without it the API
//     replies 403 {"error":"Downloads must be started from the file page."}.
//  2. Cloudflare Turnstile must be DISABLED for the file. The public file page
//     exposes window.PATRINS_DL.turnstileSiteKey; when the owner enables
//     Turnstile it is non-empty and the token endpoint rejects the request unless
//     a valid "cf_turnstile_response" is supplied.
//
// The second point is the hard limit of this driver: "cf_turnstile_response" is a
// challenge token that can only be produced by solving the Cloudflare Turnstile
// widget in a real browser, which a plain HTTP driver cannot do. As a result:
//
//   - Files with Turnstile disabled (the common case) download normally through
//     the returned direct dl.patrins.com link.
//   - Files with Turnstile enabled cannot be downloaded; Link surfaces the API
//     error instead of returning a link.
//
// This only affects public share downloads. Mounting the account's own drive via
// the official WebDAV endpoint (scope webdav:access) is unaffected by Turnstile.

package patrins

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

type Patrins struct {
	model.Storage
	Addition
}

func (d *Patrins) Config() driver.Config {
	return config
}

func (d *Patrins) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *Patrins) Init(ctx context.Context) error {
	d.APIKey = strings.TrimSpace(d.APIKey)
	d.OAuthToken = strings.TrimSpace(d.OAuthToken)
	if d.bearerToken() == "" {
		return fmt.Errorf("Patrins: api_key is required")
	}

	// Validate the credentials through the account endpoint.
	var info authMeResp
	if err := d.request(ctx, http.MethodGet, "/api/auth/me", nil, nil, nil, &info); err != nil {
		return fmt.Errorf("Patrins: failed to validate credentials: %w", err)
	}
	if strings.TrimSpace(info.User.ID) == "" {
		return fmt.Errorf("Patrins: invalid credentials")
	}
	return nil
}

func (d *Patrins) Drop(ctx context.Context) error {
	return nil
}

func (d *Patrins) GetRoot(ctx context.Context) (model.Obj, error) {
	return &model.Object{
		ID:       rootID,
		Path:     "/",
		Name:     "root",
		IsFolder: true,
		Modified: d.GetStorage().Modified,
	}, nil
}

func (d *Patrins) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	folderID, err := parseFolderID(dir)
	if err != nil {
		return nil, err
	}
	parentPath := "/"
	if dir != nil && dir.GetPath() != "" {
		parentPath = dir.GetPath()
	}

	// Folders of this directory.
	var folders folderListResp
	if err := d.request(ctx, http.MethodGet, "/api/folders", map[string]string{
		"parentId": folderID,
	}, nil, nil, &folders); err != nil {
		return nil, fmt.Errorf("Patrins: failed to list folders: %w", err)
	}

	objs := make([]model.Obj, 0, len(folders.Folders))
	for _, folder := range folders.Folders {
		id := strings.TrimSpace(folder.ID)
		name := strings.TrimSpace(folder.Name)
		if id == "" || name == "" {
			continue
		}
		objs = append(objs, &model.Object{
			ID:       folderObjectID(id),
			Path:     joinObjectPath(parentPath, name),
			Name:     name,
			IsFolder: true,
			Modified: parsePatrinsTime(folder.createdTime()),
		})
	}

	// Files of this directory, paginated with limit/offset.
	offset := 0
	for {
		var files filesResp
		if err := d.request(ctx, http.MethodGet, filesPath(folderID), map[string]string{
			"limit":  strconv.Itoa(filesPageLimit),
			"offset": strconv.Itoa(offset),
		}, nil, nil, &files); err != nil {
			return nil, fmt.Errorf("Patrins: failed to list files: %w", err)
		}
		for _, file := range files.Files {
			id := strings.TrimSpace(file.ID)
			name := file.name()
			if id == "" || name == "" {
				continue
			}
			objs = append(objs, &model.Object{
				ID:       fileObjectID(id),
				Path:     joinObjectPath(parentPath, name),
				Name:     name,
				Size:     file.SizeBytes,
				IsFolder: false,
				Modified: parsePatrinsTime(firstNonEmpty(file.CreatedAt, file.UpdatedAt)),
			})
		}
		if !files.HasMore || len(files.Files) == 0 {
			break
		}
		offset += len(files.Files)
		if offset >= 100000 { // safety valve
			break
		}
	}
	return objs, nil
}

func (d *Patrins) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	if file == nil {
		return nil, fmt.Errorf("Patrins: file is nil")
	}
	if file.IsDir() {
		return nil, fmt.Errorf("Patrins: cannot download a folder")
	}
	id, err := fileIDOf(file)
	if err != nil {
		return nil, err
	}

	// The token endpoint requires the request to originate from the file page, so
	// a Referer header pointing at /f/<id> is sent. No Turnstile challenge is
	// required unless the file owner enabled it (then the API rejects the request).
	var resp downloadTokenResp
	if err := d.request(ctx, http.MethodPost, "/api/download/"+id+"/token", nil, map[string]string{
		"Referer": d.apiBase() + "/f/" + id,
	}, nil, &resp); err != nil {
		return nil, fmt.Errorf("Patrins: failed to get download link: %w", err)
	}
	url := strings.TrimSpace(resp.DownloadURL)
	if url == "" {
		if msg := strings.TrimSpace(resp.Error); msg != "" {
			return nil, fmt.Errorf("Patrins: failed to get download link: %s", msg)
		}
		return nil, fmt.Errorf("Patrins: download endpoint returned an empty url")
	}
	// The dl.patrins.com link is direct and supports HTTP Range, so it is handed
	// to OpenList as-is; OpenList may still proxy it when web_proxy is enabled.
	return &model.Link{URL: url}, nil
}

var (
	_ driver.Driver    = (*Patrins)(nil)
	_ driver.GetRooter = (*Patrins)(nil)
)
