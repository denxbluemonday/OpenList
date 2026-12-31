package mocha

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

// request performs an authenticated request against the Mocha API. The API key
// is sent as an "Authorization: Bearer" header. On a non-2xx response the
// server "error" message is returned; otherwise the decoded JSON is stored into
// result when it is not nil.
func (d *Mocha) request(ctx context.Context, method, path string, query map[string]string, body, result any) error {
	req := base.RestyClient.R().
		SetContext(ctx).
		SetHeader("Accept", "application/json").
		SetHeader("Authorization", "Bearer "+strings.TrimSpace(d.APIKey))
	for k, v := range query {
		req.SetQueryParam(k, v)
	}
	if body != nil {
		req.SetHeader("Content-Type", "application/json").SetBody(body)
	}
	if result != nil {
		req.SetResult(result)
	}
	res, err := req.Execute(method, DefaultAPIBase+path)
	if err != nil {
		return err
	}
	if res.IsError() {
		return fmt.Errorf("Mocha: unexpected status %d: %s", res.StatusCode(), strings.TrimSpace(res.String()))
	}
	return nil
}

// rootPath returns the configured account path mapped to the storage root,
// normalized (leading "/", no trailing "/" except for the root itself).
func (d *Mocha) rootPath() string {
	p := utils.FixAndCleanPath(strings.TrimSpace(d.RootFolderPath))
	if p == "" {
		return DefaultRootPath
	}
	return p
}

// dirPathOf returns the Mocha account path of dir, normalized with a trailing
// "/" as expected by the listing API (e.g. "/" or "/music/").
func (d *Mocha) dirPathOf(dir model.Obj) string {
	if dir == nil {
		return ensureTrailingSlash(d.rootPath())
	}
	p := strings.TrimSpace(dir.GetPath())
	if p == "" {
		p = d.rootPath()
	}
	return ensureTrailingSlash(utils.FixAndCleanPath(p))
}

// ensureTrailingSlash makes a Mocha directory path end with "/".
func ensureTrailingSlash(p string) string {
	p = strings.TrimSpace(p)
	if p == "" {
		return "/"
	}
	if !strings.HasPrefix(p, "/") {
		p = "/" + p
	}
	if !strings.HasSuffix(p, "/") {
		p += "/"
	}
	return p
}

// joinObjectPath appends a child name to a parent (account) path.
func joinObjectPath(parent, name string) string {
	if parent == "" || parent == "/" {
		return "/" + name
	}
	return strings.TrimSuffix(parent, "/") + "/" + name
}

// parentPathOf returns the parent directory path (with trailing "/") of a path.
func parentPathOf(p string) string {
	trimmed := strings.TrimSuffix(ensureTrailingSlash(p), "/")
	if trimmed == "" {
		return "/"
	}
	idx := strings.LastIndex(trimmed, "/")
	if idx <= 0 {
		return "/"
	}
	return trimmed[:idx+1]
}

// parseMochaTime parses the RFC3339 timestamps used by the API. An unparsable
// value yields the zero time.
func parseMochaTime(value string) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, value); err == nil {
			return t
		}
	}
	return time.Time{}
}

// fileID returns the file identifier (UUID) encoded in an object ID.
func fileID(obj model.Obj) string {
	if obj == nil {
		return ""
	}
	return strings.TrimSpace(obj.GetID())
}
