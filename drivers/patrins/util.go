package patrins

import (
	"context"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

// bearerToken returns the token used for the Authorization header: the OAuth
// access token when configured, otherwise the API key.
func (d *Patrins) bearerToken() string {
	if tok := strings.TrimSpace(d.OAuthToken); tok != "" {
		return tok
	}
	return strings.TrimSpace(d.APIKey)
}

// apiBase returns the hardcoded API base URL without a trailing slash.
func (d *Patrins) apiBase() string {
	return strings.TrimRight(DefaultAPIBase, "/")
}

// request performs an authenticated request against the Patrins API. Empty query
// values are skipped so that optional parameters (such as the root parentId) can
// be passed unconditionally. A non-nil body is JSON-encoded by Resty. When result
// is non-nil the 2xx JSON body is decoded into it; on an error status the decoded
// {"error": "..."} message is returned.
func (d *Patrins) request(ctx context.Context, method, endpoint string, query, headers map[string]string, body, result any) error {
	req := base.RestyClient.R().
		SetContext(ctx).
		SetHeader("Accept", "application/json").
		SetHeader("Authorization", "Bearer "+d.bearerToken())
	for k, v := range query {
		if strings.TrimSpace(v) == "" {
			continue
		}
		req.SetQueryParam(k, v)
	}
	for k, v := range headers {
		req.SetHeader(k, v)
	}
	if body != nil {
		req.SetBody(body)
	}
	if result != nil {
		req.SetResult(result)
	}
	req.SetError(&apiError{})

	res, err := req.Execute(method, d.apiBase()+endpoint)
	if err != nil {
		return err
	}
	if res.IsError() {
		msg := ""
		if apiErr, ok := res.Error().(*apiError); ok && apiErr != nil {
			msg = apiErr.message()
		}
		if msg == "" {
			msg = strings.TrimSpace(res.String())
		}
		return fmt.Errorf("Patrins: request failed with status %d: %s", res.StatusCode(), msg)
	}
	return nil
}

// folderObjectID and fileObjectID build the opaque object ids used internally.
// Folder ids and file ids come from different endpoints, so they are tagged to
// stay unambiguous.
func folderObjectID(id string) string {
	return "folder:" + id
}

func fileObjectID(id string) string {
	return "file:" + id
}

// filesPath returns the files listing endpoint for a folder id ("" = root).
func filesPath(folderID string) string {
	if folderID == "" {
		return "/api/files/folder"
	}
	return "/api/files/folder/" + url.PathEscape(folderID)
}

// parseFolderID extracts the raw folder id from a directory object. The storage
// root (nil, "", or the root sentinel) maps to "" which means the account root.
func parseFolderID(dir model.Obj) (string, error) {
	if dir == nil {
		return "", nil
	}
	id := strings.TrimSpace(dir.GetID())
	if id == "" || id == rootID {
		return "", nil
	}
	if strings.HasPrefix(id, "file:") {
		return "", fmt.Errorf("Patrins: %q is a file id, not a folder id", id)
	}
	return strings.TrimPrefix(id, "folder:"), nil
}

// fileIDOf extracts the raw file id from a file object.
func fileIDOf(obj model.Obj) (string, error) {
	if obj == nil {
		return "", fmt.Errorf("Patrins: nil object")
	}
	id := strings.TrimSpace(obj.GetID())
	if id == "" || id == rootID {
		return "", fmt.Errorf("Patrins: %q has no file id", obj.GetName())
	}
	if strings.HasPrefix(id, "folder:") {
		return "", fmt.Errorf("Patrins: %q is a folder, not a file", obj.GetName())
	}
	return strings.TrimPrefix(id, "file:"), nil
}

// joinObjectPath appends a child name to a parent path.
func joinObjectPath(parent, name string) string {
	if parent == "" || parent == "/" {
		return "/" + name
	}
	return strings.TrimSuffix(parent, "/") + "/" + name
}

// parsePatrinsTime parses the timestamps returned by the API ("YYYY-MM-DD HH:MM:SS",
// RFC3339 and RFC3339 with fractional seconds are accepted). An unparsable value
// yields the zero time.
func parsePatrinsTime(value string) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	for _, layout := range []string{"2006-01-02 15:04:05", time.RFC3339, time.RFC3339Nano} {
		if t, err := time.Parse(layout, value); err == nil {
			return t
		}
	}
	return time.Time{}
}

// firstNonEmpty returns the first non-blank value.
func firstNonEmpty(values ...string) string {
	for _, v := range values {
		if strings.TrimSpace(v) != "" {
			return v
		}
	}
	return ""
}
