package fastt

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
)

// storageHost serves the actual file bytes (streamUrl / download redirect).
const storageHost = "s1.fastt.gg"

// maxDownloadAttempts bounds the fallback polling of the download route after
// the page's countdown has been awaited (one attempt per second).
const maxDownloadAttempts = 6

// dataPageRe matches the Inertia server-rendered JSON payload of a page.
var dataPageRe = regexp.MustCompile(`(?s)<script[^>]*data-page="app"[^>]*>(.*?)</script>`)

// streamURLRe is a loose fallback that finds "streamUrl":"..." in a page.
var streamURLRe = regexp.MustCompile(`"streamUrl":"([^"]+)"`)

// request performs an authenticated JSON request against the Fastt API. body is
// marshalled as JSON when it is not nil.
func (d *Fastt) request(ctx context.Context, method, path string, query map[string]string, body, out any) error {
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
	if out != nil {
		req.SetResult(out)
	}
	res, err := req.Execute(method, APIBase+path)
	if err != nil {
		return err
	}
	if res.IsError() {
		return decodeAPIError(res.StatusCode(), res.Body())
	}
	return nil
}

// decodeAPIError turns a Fastt error body into a readable error.
func decodeAPIError(status int, body []byte) error {
	var e struct {
		Message string              `json:"message"`
		Errors  map[string][]string `json:"errors"`
	}
	if json.Unmarshal(body, &e) == nil {
		if msg := strings.TrimSpace(e.Message); msg != "" {
			return fmt.Errorf("Fastt: %s (HTTP %d)", msg, status)
		}
		for field, msgs := range e.Errors {
			if len(msgs) > 0 {
				return fmt.Errorf("Fastt: %s: %s (HTTP %d)", field, strings.Join(msgs, "; "), status)
			}
		}
	}
	return fmt.Errorf("Fastt: unexpected status %d: %s", status, strings.TrimSpace(string(body)))
}

// listFiles returns every file in a folder. folderID is the numeric folder id
// as a string, or "" for the top level.
func (d *Fastt) listFiles(ctx context.Context, folderID string) ([]fileEntry, error) {
	var all []fileEntry
	for page := 1; ; page++ {
		query := map[string]string{
			"folder_id": folderID, // "" -> top level
			"per_page":  strconv.Itoa(filesPerPage),
			"page":      strconv.Itoa(page),
		}
		var resp filesResp
		if err := d.request(ctx, http.MethodGet, "/files", query, nil, &resp); err != nil {
			return nil, err
		}
		all = append(all, resp.Data...)
		if resp.LastPage <= page || len(resp.Data) == 0 {
			break
		}
	}
	return all, nil
}

// listFolders returns every folder of the account (flat, with parent_id).
func (d *Fastt) listFolders(ctx context.Context) ([]folderEntry, error) {
	var resp foldersResp
	if err := d.request(ctx, http.MethodGet, "/folders", nil, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Data, nil
}

// resolveDownloadURL returns a direct, range-capable URL for a file.
//
// Fastt exposes no download endpoint in its API, so the public file page is
// scraped: media files carry a ready-made "streamUrl", while other files (whose
// streamUrl is null) are resolved through the page's download route
// "POST /f/<code>/download". That route is gated by a short countdown that
// starts when the page is loaded, so it is only called after waiting for it.
func (d *Fastt) resolveDownloadURL(ctx context.Context, code string) (string, error) {
	jar, err := cookiejar.New(nil)
	if err != nil {
		return "", err
	}
	client := &http.Client{
		Jar:     jar,
		Timeout: 60 * time.Second,
		// Keep redirects manual so the download Location can be read.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	body, err := getPage(ctx, client, DefaultBase+"/f/"+url.PathEscape(code))
	if err != nil {
		return "", err
	}
	streamURL, countdown := parsePage(body)
	if streamURL != "" {
		return streamURL, nil
	}

	// Non-media file: the download route is only accepted once the page's
	// countdown has elapsed, and it bounces back to the file page until then.
	// Wait it out, then poll as a safety net for a slightly late gate.
	if countdown < 1 {
		countdown = 5
	}
	if err := sleepCtx(ctx, time.Duration(countdown)*time.Second); err != nil {
		return "", err
	}
	var lastErr error
	for attempt := 0; attempt < maxDownloadAttempts; attempt++ {
		if attempt > 0 {
			if err := sleepCtx(ctx, time.Second); err != nil {
				return "", err
			}
		}
		u, err := requestDownloadURL(ctx, client, code)
		if err == nil {
			return u, nil
		}
		lastErr = err
	}
	return "", lastErr
}

// getPage fetches a page with the given client (so its cookie jar is filled).
func getPage(ctx context.Context, client *http.Client, pageURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, pageURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", base.UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml")
	res, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("Fastt: failed to load file page: %w", err)
	}
	defer res.Body.Close()
	body, err := io.ReadAll(res.Body)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("Fastt: file page returned HTTP %d", res.StatusCode)
	}
	return body, nil
}

// requestDownloadURL posts to the file page's download route and returns the
// URL it redirects to. The route accepts an empty Turnstile token ("bot") but
// needs the page's CSRF cookie; on success it answers 302 (Location) or, for
// Inertia requests, 409 (X-Inertia-Location).
func requestDownloadURL(ctx context.Context, client *http.Client, code string) (string, error) {
	pageURL := DefaultBase + "/f/" + url.PathEscape(code)
	xsrf := xsrfCookie(client)
	if xsrf == "" {
		return "", fmt.Errorf("Fastt: no CSRF cookie returned by the file page")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, pageURL+"/download", strings.NewReader(`{"bot":null}`))
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", base.UserAgent)
	req.Header.Set("Accept", "text/html, application/xhtml+xml")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("X-XSRF-TOKEN", xsrf)
	req.Header.Set("Origin", DefaultBase)
	req.Header.Set("Referer", pageURL)
	res, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("Fastt: download request failed: %w", err)
	}
	defer res.Body.Close()
	_, _ = io.Copy(io.Discard, res.Body)
	location := strings.TrimSpace(res.Header.Get("X-Inertia-Location"))
	if location == "" {
		location = strings.TrimSpace(res.Header.Get("Location"))
	}
	if !isStorageURL(location) {
		return "", fmt.Errorf("Fastt: download route did not return a file URL (HTTP %d)", res.StatusCode)
	}
	return location, nil
}

// xsrfCookie returns the URL-decoded XSRF-TOKEN cookie held by the client.
func xsrfCookie(client *http.Client) string {
	if client.Jar == nil {
		return ""
	}
	u, err := url.Parse(DefaultBase)
	if err != nil {
		return ""
	}
	for _, c := range client.Jar.Cookies(u) {
		if c.Name == "XSRF-TOKEN" && strings.TrimSpace(c.Value) != "" {
			if dec, err := url.PathUnescape(c.Value); err == nil {
				return dec
			}
			return c.Value
		}
	}
	return ""
}

// isStorageURL reports whether rawURL points at Fastt's storage host.
func isStorageURL(rawURL string) bool {
	u, err := url.Parse(rawURL)
	return err == nil && u.Host == storageHost
}

// parsePage extracts props.file.streamUrl (media) and props.countdown from a
// file page. streamUrl is "" for non-media files, which need the download route.
func parsePage(body []byte) (streamURL string, countdown int) {
	if m := dataPageRe.FindSubmatch(body); m != nil {
		var p pagePayload
		if json.Unmarshal(m[1], &p) == nil {
			streamURL = strings.TrimSpace(p.Props.File.StreamURL)
			countdown = p.Props.Countdown
		}
	}
	if streamURL == "" {
		// Fallback: find "streamUrl":"..." directly in the page.
		if m := streamURLRe.FindSubmatch(body); m != nil {
			if u := strings.TrimSpace(strings.ReplaceAll(string(m[1]), `\/`, "/")); u != "null" {
				streamURL = u
			}
		}
	}
	return streamURL, countdown
}

// sleepCtx sleeps for d, returning early if ctx is done.
func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// joinObjectPath appends a child name to a parent path.
func joinObjectPath(parent, name string) string {
	if parent == "" || parent == "/" {
		return "/" + name
	}
	return strings.TrimSuffix(parent, "/") + "/" + name
}

// parentPathOf returns the parent directory path of a path (or "/").
func parentPathOf(p string) string {
	p = strings.TrimRight(strings.TrimSpace(p), "/")
	if p == "" {
		return "/"
	}
	if idx := strings.LastIndex(p, "/"); idx > 0 {
		return p[:idx]
	}
	return "/"
}

// parseTime parses the RFC3339 timestamps used by the API.
func parseTime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC3339Nano, time.RFC3339} {
		if t, err := time.Parse(layout, s); err == nil {
			return t
		}
	}
	return time.Time{}
}
