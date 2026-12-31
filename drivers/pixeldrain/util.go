package pixeldrain

import (
	"context"
	"encoding/base64"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

// authHeader builds the HTTP Basic authorization value for the API key.
// Pixeldrain ignores the username, so an empty one is used.
func (d *Pixeldrain) authHeader() string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(":"+d.APIKey))
}

// apiRequest performs an authenticated request against the JSON API and
// decodes the response into out (when non-nil). For requests with a body the
// caller passes contentLength >= 0; -1 leaves the length unset.
func (d *Pixeldrain) apiRequest(ctx context.Context, method, endpoint string, body io.Reader, contentLength int64, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, DefaultAPIBase+endpoint, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", d.authHeader())
	req.Header.Set("User-Agent", base.UserAgent)
	req.Header.Set("Accept", "application/json")
	if body != nil {
		// The PUT upload endpoint requires a raw body, never multipart.
		req.Header.Set("Content-Type", "application/octet-stream")
	}
	if contentLength >= 0 {
		req.ContentLength = contentLength
	}
	res, err := base.HttpClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return fmt.Errorf("Pixeldrain: HTTP %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	if out != nil {
		if err := utils.Json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("Pixeldrain: failed to decode response: %w", err)
		}
	}
	return nil
}

// apiGet is apiRequest for a bodyless GET.
func (d *Pixeldrain) apiGet(ctx context.Context, endpoint string, out any) error {
	return d.apiRequest(ctx, http.MethodGet, endpoint, nil, -1, out)
}

// objectFromFile maps an API file object to an OpenList object.
func objectFromFile(f fileInfo, parentPath string) model.Obj {
	return &model.Object{
		ID:       f.ID,
		Path:     joinObjectPath(parentPath, f.Name),
		Name:     f.Name,
		Size:     f.Size,
		Modified: f.DateUpload,
		Ctime:    f.DateUpload,
		IsFolder: false,
	}
}

// joinObjectPath appends a child name to a parent path.
func joinObjectPath(parent, name string) string {
	if parent == "" || parent == "/" {
		return "/" + name
	}
	return strings.TrimSuffix(parent, "/") + "/" + name
}
