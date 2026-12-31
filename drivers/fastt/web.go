package fastt

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

// webClient lazily builds the HTTP client used for the website session routes.
// It keeps a cookie jar (session) and does not follow redirects so the
// redirect that signals success or failure can be inspected.
func (d *Fastt) webClient() *http.Client {
	d.webOnce.Do(func() {
		d.webCli = newSessionClient()
	})
	return d.webCli
}

// ensureLoginLocked logs in when no session is active. The caller holds webMu.
func (d *Fastt) ensureLoginLocked(ctx context.Context) error {
	if d.loggedIn {
		return nil
	}
	email := strings.TrimSpace(d.Username)
	if email == "" || d.Password == "" {
		return fmt.Errorf("Fastt: username (email) and password are required for this operation")
	}
	// Load the login page first to obtain a fresh session + CSRF cookie.
	if _, _, _, err := d.rawWeb(ctx, http.MethodGet, "/login", nil, "text/html,application/xhtml+xml"); err != nil {
		return err
	}
	payload := map[string]any{"email": email, "password": d.Password, "remember": false}
	status, location, raw, err := d.rawWeb(ctx, http.MethodPost, "/login", payload, "application/json")
	if err != nil {
		return err
	}
	switch {
	case status == http.StatusUnprocessableEntity || status == http.StatusUnauthorized || status == http.StatusForbidden:
		return webError("login", status, raw)
	case status == http.StatusFound && !isLoginRedirect(location):
		// The session only becomes active for the write routes after a page
		// load, so prime it by loading the dashboard once. Without this the
		// first write still takes effect but answers with a redirect to
		// /login (which would look like a failure).
		if _, _, _, err := d.rawWeb(ctx, http.MethodGet, "/files", nil, "text/html,application/xhtml+xml"); err != nil {
			return err
		}
		d.loggedIn = true
		return nil
	default:
		return fmt.Errorf("Fastt: login failed (HTTP %d)", status)
	}
}

// webRequest performs a website request, logging in on demand and re-logging in
// once when the session has expired (detected as a redirect back to /login).
func (d *Fastt) webRequest(ctx context.Context, method, path string, body any) (int, string, []byte, error) {
	d.webMu.Lock()
	defer d.webMu.Unlock()
	if err := d.ensureLoginLocked(ctx); err != nil {
		return 0, "", nil, err
	}
	status, location, raw, err := d.rawWeb(ctx, method, path, body, "application/json")
	if err != nil {
		return 0, "", nil, err
	}
	if method != http.MethodGet && isLoginRedirect(location) {
		d.loggedIn = false
		if err := d.ensureLoginLocked(ctx); err != nil {
			return 0, "", nil, err
		}
		return d.rawWeb(ctx, method, path, body, "application/json")
	}
	return status, location, raw, nil
}

// rawWeb performs one website request with the current session cookies.
func (d *Fastt) rawWeb(ctx context.Context, method, path string, body any, accept string) (int, string, []byte, error) {
	var reader io.Reader
	if body != nil {
		payload, err := utils.Json.Marshal(body)
		if err != nil {
			return 0, "", nil, err
		}
		reader = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, DefaultBase+path, reader)
	if err != nil {
		return 0, "", nil, err
	}
	req.Header.Set("User-Agent", base.UserAgent)
	if accept != "" {
		req.Header.Set("Accept", accept)
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token := xsrfCookie(d.webClient()); token != "" {
		req.Header.Set("X-XSRF-TOKEN", token)
	}
	res, err := d.webClient().Do(req)
	if err != nil {
		return 0, "", nil, fmt.Errorf("Fastt: request %s failed: %w", path, err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return res.StatusCode, res.Header.Get("Location"), nil, err
	}
	return res.StatusCode, res.Header.Get("Location"), raw, nil
}

// isLoginRedirect reports whether a redirect Location points at the login page.
func isLoginRedirect(location string) bool {
	return strings.Contains(location, "/login")
}

// webSuccess reports whether a website write route call succeeded (a redirect,
// or a 2xx, that does not bounce back to the login page).
func webSuccess(status int, location string) bool {
	if isLoginRedirect(location) {
		return false
	}
	switch status {
	case http.StatusFound, http.StatusOK, http.StatusCreated, http.StatusNoContent:
		return true
	default:
		return false
	}
}

// webError turns a website error response into a readable error.
func webError(what string, status int, body []byte) error {
	var e webErrors
	if json.Unmarshal(body, &e) == nil {
		if msg := strings.TrimSpace(e.Message); msg != "" {
			return fmt.Errorf("Fastt: %s: %s (HTTP %d)", what, msg, status)
		}
		for field, msgs := range e.Errors {
			if len(msgs) > 0 {
				return fmt.Errorf("Fastt: %s: %s: %s (HTTP %d)", what, field, strings.Join(msgs, "; "), status)
			}
		}
	}
	return fmt.Errorf("Fastt: %s failed (HTTP %d): %s", what, status, strings.TrimSpace(string(body)))
}

// fileNumericID returns a file's numeric database id, which the website routes
// require (they do not accept the code). The dashboard search is used and the
// entry is matched by its share link.
func (d *Fastt) fileNumericID(ctx context.Context, code, name string) (int64, error) {
	name = strings.TrimSpace(name)
	code = strings.TrimSpace(code)
	if name == "" {
		return 0, fmt.Errorf("Fastt: cannot resolve the website id of an unnamed file")
	}
	path := "/files?q=" + url.QueryEscape(name)
	for page := 0; page < 10; page++ {
		status, _, raw, err := d.webRequest(ctx, http.MethodGet, path, nil)
		if err != nil {
			return 0, err
		}
		if status != http.StatusOK {
			return 0, webError("search file", status, raw)
		}
		files, next := parseDashboardFiles(raw)
		for _, f := range files {
			if code != "" && strings.HasSuffix(strings.TrimSpace(f.URL), "/f/"+code) {
				return f.ID, nil
			}
		}
		if next == "" {
			break
		}
		path = urlPath(next)
	}
	return 0, fmt.Errorf("Fastt: could not find the website id of %q", name)
}

// folderIDByName returns the numeric id of a folder by name under a parent
// ("" means the top level).
func (d *Fastt) folderIDByName(ctx context.Context, name, parentID string) (string, error) {
	folders, err := d.listFolders(ctx)
	if err != nil {
		return "", err
	}
	for _, f := range folders {
		if strings.TrimSpace(f.Name) != name {
			continue
		}
		if parentID == "" {
			if f.ParentID == nil {
				return strconv.FormatInt(f.ID, 10), nil
			}
			continue
		}
		if f.ParentID != nil && strconv.FormatInt(*f.ParentID, 10) == parentID {
			return strconv.FormatInt(f.ID, 10), nil
		}
	}
	return "", fmt.Errorf("Fastt: newly created folder %q not found", name)
}

// parseDashboardFiles extracts the file rows and next-page URL from a
// dashboard /files page.
func parseDashboardFiles(body []byte) ([]dashboardFile, string) {
	m := dataPageRe.FindSubmatch(body)
	if m == nil {
		return nil, ""
	}
	var p dashboardPage
	if json.Unmarshal(m[1], &p) != nil {
		return nil, ""
	}
	next := ""
	if p.Props.Files.NextPageURL != nil {
		next = strings.TrimSpace(*p.Props.Files.NextPageURL)
	}
	return p.Props.Files.Data, next
}

// urlPath converts an absolute URL to a path (with query) for a request.
func urlPath(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return "/files"
	}
	p := u.Path
	if p == "" {
		p = "/files"
	}
	if u.RawQuery != "" {
		p += "?" + u.RawQuery
	}
	return p
}
