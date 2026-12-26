package filester

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

const filesPerPage = 100

// apiBase returns the configured API base URL without a trailing slash.
func (d *Filester) apiBase() string {
	base := strings.TrimRight(strings.TrimSpace(d.APIBase), "/")
	if base == "" {
		base = DefaultAPIBase
	}
	return base
}

func (d *Filester) userAgent() string {
	if ua := strings.TrimSpace(d.UserAgent); ua != "" {
		return ua
	}
	return DefaultUserAgent
}

// requestJSON performs an authenticated request against the Filester API. The
// Bearer token is added when an API key is configured; the decoded JSON is
// stored into result when it is not nil. Callers inspect result.Err() for API
// level failures reported through the {"success":false,"message":...} envelope.
func (d *Filester) requestJSON(ctx context.Context, method, path string, query map[string]string, body, result any) error {
	req := base.RestyClient.R().
		SetContext(ctx).
		SetHeader("Accept", "application/json").
		SetHeader("User-Agent", d.userAgent())
	if key := strings.TrimSpace(d.APIKey); key != "" {
		req.SetHeader("Authorization", "Bearer "+key)
	}
	for k, v := range query {
		req.SetQueryParam(k, v)
	}
	if body != nil {
		req.SetBody(body)
	}
	if result != nil {
		req.SetResult(result)
	}
	res, err := req.Execute(method, d.apiBase()+path)
	if err != nil {
		return err
	}
	if result == nil && res.IsError() {
		return fmt.Errorf("Filester: unexpected status %d: %s", res.StatusCode(), strings.TrimSpace(res.String()))
	}
	return nil
}

// requestDownload calls the public download endpoint that mints a short-lived
// CDN URL for a file slug. It is unauthenticated and lives on the main domain.
func (d *Filester) requestDownload(ctx context.Context, slug string, result any) error {
	res, err := base.RestyClient.R().
		SetContext(ctx).
		SetHeader("Accept", "application/json").
		SetHeader("Content-Type", "application/json").
		SetHeader("User-Agent", d.userAgent()).
		SetBody(map[string]string{"file_slug": slug}).
		SetResult(result).
		Post(DownloadEndpoint)
	if err != nil {
		return err
	}
	if res.IsError() {
		return fmt.Errorf("Filester: download token status %d: %s", res.StatusCode(), strings.TrimSpace(res.String()))
	}
	return nil
}

// rootFolderID returns the configured root folder identifier ("root" by default).
func (d *Filester) rootFolderID() string {
	root := strings.TrimSpace(d.RootFolderID)
	if root == "" {
		root = RootFolderID
	}
	return root
}

// folderIDOf returns the folder identifier used to scope a listing or a move.
func (d *Filester) folderIDOf(dir model.Obj) string {
	if dir == nil {
		return d.rootFolderID()
	}
	id := strings.TrimSpace(dir.GetID())
	if id == "" {
		return d.rootFolderID()
	}
	return id
}

// folderBelongsTo reports whether the folder is a direct child of parent.
func folderBelongsTo(fo folderEntry, parent string) bool {
	p := fo.parentOf()
	if parent == RootFolderID {
		return p == "" || p == RootFolderID
	}
	return p == parent
}

// slugFromURL extracts the Filester slug from a file url (the last path segment).
func slugFromURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if i := strings.LastIndex(raw, "/"); i >= 0 {
		return raw[i+1:]
	}
	return raw
}

// joinObjectPath appends a child name to a parent path.
func joinObjectPath(parent, name string) string {
	if parent == "" || parent == "/" {
		return "/" + name
	}
	return strings.TrimSuffix(parent, "/") + "/" + name
}

// parseFilesterTime parses the RFC3339 timestamps used by the API.
func parseFilesterTime(value string) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339, "2006-01-02T15:04:05"} {
		if t, err := time.Parse(layout, value); err == nil {
			return t
		}
	}
	return time.Time{}
}

// itoa is a small helper for building query parameters.
func itoa(n int) string {
	return strconv.Itoa(n)
}
