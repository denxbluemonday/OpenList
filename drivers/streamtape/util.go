package streamtape

import (
	"context"
	"fmt"
	"net/url"
	stdpath "path"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

const rateLimitAttempts = 4

// request performs an authenticated GET against the Streamtape API. The account
// login and API key are always sent as query parameters; empty params are
// dropped (e.g. the root folder is listed by omitting "folder" entirely). The
// decoded JSON is stored into result when it is not nil. Callers inspect the
// envelope via apiResponse.err() for API-level failures.
//
// The provider answers rate limiting with HTTP 200 and status 429 in the
// envelope ("Rate Limit Exceeded!!!", observed after a burst of calls); such
// responses are retried with a short backoff.
func (d *Streamtape) request(ctx context.Context, endpoint string, params map[string]string, result any) error {
	values := url.Values{}
	values.Set("login", d.Login)
	values.Set("key", d.APIKey)
	for k, v := range params {
		if v != "" {
			values.Set(k, v)
		}
	}
	requestURL := DefaultAPIBase + endpoint + "?" + values.Encode()

	for attempt := 0; ; attempt++ {
		res, err := base.RestyClient.R().
			SetContext(ctx).
			SetHeader("Accept", "application/json").
			SetHeader("User-Agent", DefaultUserAgent).
			SetResult(result).
			Get(requestURL)
		if err != nil {
			return err
		}
		if res.IsError() {
			return fmt.Errorf("Streamtape: unexpected HTTP %d: %s", res.StatusCode(), strings.TrimSpace(res.String()))
		}
		if st, ok := result.(apiStatus); ok && st.responseStatus() == 429 && attempt < rateLimitAttempts-1 {
			if err := sleepCtx(ctx, time.Duration(attempt+1)*3*time.Second); err != nil {
				return err
			}
			continue
		}
		return nil
	}
}

// sleepCtx waits for the given duration unless the context is cancelled first.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

var waitSecondsRe = regexp.MustCompile(`(?i)wait\s+(\d+)\s+more\s+seconds`)

// parseWaitSeconds extracts the remaining seconds from the
// "You need to wait N more seconds" error message.
func parseWaitSeconds(msg string) (int, bool) {
	m := waitSecondsRe.FindStringSubmatch(msg)
	if len(m) != 2 {
		return 0, false
	}
	n, err := strconv.Atoi(m[1])
	if err != nil {
		return 0, false
	}
	return n, true
}

// joinObjectPath appends a child name to a parent path.
func joinObjectPath(parent, name string) string {
	if parent == "" || parent == "/" {
		return "/" + name
	}
	return strings.TrimSuffix(parent, "/") + "/" + name
}

// linkIDFromURL extracts the file id (linkid) from a Streamtape file link such
// as "https://streamtape.com/v/<linkid>/<name>".
func linkIDFromURL(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	const marker = "/v/"
	if i := strings.Index(raw, marker); i >= 0 {
		rest := raw[i+len(marker):]
		if j := strings.IndexByte(rest, '/'); j >= 0 {
			return rest[:j]
		}
		return rest
	}
	return ""
}

// folderObject converts an API folder entry into a model.Obj. The folder id is
// used directly as the object ID; the account root is represented by the empty
// id (see GetRoot).
func (f folderItem) object(parentPath string) *model.Object {
	return &model.Object{
		ID:       strings.TrimSpace(f.ID),
		Path:     joinObjectPath(parentPath, strings.TrimSpace(f.Name)),
		Name:     strings.TrimSpace(f.Name),
		IsFolder: true,
	}
}

// fileObject converts an API file entry into a model.Obj. The file id used by
// every file endpoint (dlticket, dl, rename, move, delete) is the linkid; when
// it is missing it is parsed from the file link.
func (f fileItem) object(parentPath string) (*model.Object, error) {
	name := strings.TrimSpace(f.Name)
	if name == "" {
		return nil, fmt.Errorf("Streamtape: a file has no name")
	}
	id := strings.TrimSpace(f.LinkID)
	if id == "" {
		id = linkIDFromURL(f.Link)
	}
	if id == "" {
		return nil, fmt.Errorf("Streamtape: file %q has no file id", name)
	}
	var modified time.Time
	if f.CreatedAt > 0 {
		modified = time.Unix(f.CreatedAt, 0)
	}
	return &model.Object{
		ID:       id,
		Path:     joinObjectPath(parentPath, name),
		Name:     name,
		Size:     f.Size,
		Modified: modified,
		IsFolder: false,
	}, nil
}

// folderIDOf returns the folder id used to scope an API call. The account root
// is the empty id (the "folder"/"pid" params are then omitted).
func folderIDOf(dir model.Obj) string {
	if dir == nil {
		return ""
	}
	return strings.TrimSpace(dir.GetID())
}

// parentPathOf returns the parent directory path of an object path ("/" for a
// top-level object).
func parentPathOf(obj model.Obj) string {
	if obj == nil {
		return "/"
	}
	p := obj.GetPath()
	if p == "" || p == "/" {
		return "/"
	}
	return stdpath.Dir(p)
}

// deferredTicketURL builds the provider ticket request URL that the external
// download proxy must execute from its own IP.
// It is only used when down_proxy_url is set (deferred mode); the proxy performs
// dlticket + dl itself so the final IP-bound URL matches its own egress IP.
func (d *Streamtape) deferredTicketURL(id string) string {
	values := url.Values{}
	values.Set("file", id)
	values.Set("login", d.Login)
	values.Set("key", d.APIKey)
	return DefaultAPIBase + "/file/dlticket?" + values.Encode()
}
