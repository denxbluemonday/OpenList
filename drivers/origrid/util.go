package origrid

import (
	"context"
	"encoding/json"
	"errors"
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
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/go-resty/resty/v2"
)

const (
	// maxRequestAttempts bounds the attempts made for one API request when the
	// server answers with a retryable status or the connection fails.
	maxRequestAttempts = 3
	// baseRetryBackoff is the delay before the second attempt; it doubles on
	// every further attempt.
	baseRetryBackoff = 500 * time.Millisecond
	// maxRetryAfter caps how long a single Retry-After is honoured for.
	maxRetryAfter = 5 * time.Minute
)

// origridTokenRe matches the signed download token shape
// ("<base64 payload>.<signature>"); it is the fallback when the SvelteKit data
// cannot be walked structurally.
var origridTokenRe = regexp.MustCompile(`eyJ[A-Za-z0-9_-]+\.[A-Za-z0-9_-]+`)

// apiBase returns the base URL, defaulting to DefaultAPIBase.
func (d *Origrid) apiBase() string {
	if base := strings.TrimSuffix(strings.TrimSpace(d.apiBaseURL), "/"); base != "" {
		return base
	}
	return DefaultAPIBase
}

// request performs an authenticated JSON request against the API and decodes
// the response into result when it is not nil. A non-2xx response comes back as
// *apiError.
//
// Transient failures (429 and 5xx, plus transport errors) are retried, so body
// must be re-readable (JSON only, never a stream).
func (d *Origrid) request(ctx context.Context, method, path string, query map[string]string, body, result any) error {
	res, err := d.send(ctx, method, path, query, body, result)
	if err != nil {
		return err
	}
	if res.IsSuccess() {
		return nil
	}
	return decodeAPIError(res)
}

// send executes a request, retrying transient failures (429/5xx and transport
// errors). A non-2xx status is not a Go error here; request() decodes it.
func (d *Origrid) send(ctx context.Context, method, path string, query map[string]string, body, result any) (*resty.Response, error) {
	for attempt := 0; ; attempt++ {
		req := base.RestyClient.R().
			SetContext(ctx).
			SetHeader("Accept", "application/json").
			SetHeader("Authorization", "Bearer "+strings.TrimSpace(d.APIKey))
		for k, v := range query {
			if strings.TrimSpace(v) != "" {
				req.SetQueryParam(k, v)
			}
		}
		if body != nil {
			req.SetHeader("Content-Type", "application/json").SetBody(body)
		}
		if result != nil {
			req.SetResult(result)
		}

		res, err := req.Execute(method, d.apiBase()+path)
		if err != nil {
			lastErr := fmt.Errorf("Origrid: request %s %s failed: %w", method, path, err)
			if attempt+1 >= maxRequestAttempts || ctx.Err() != nil {
				return nil, lastErr
			}
			if werr := sleepCtx(ctx, backoffDelay(attempt)); werr != nil {
				return nil, lastErr
			}
			continue
		}

		if !retryableStatus(res.StatusCode()) || attempt+1 >= maxRequestAttempts || ctx.Err() != nil {
			return res, nil
		}
		delay := backoffDelay(attempt)
		if wait, ok := retryAfter(res); ok {
			delay = wait
		}
		if werr := sleepCtx(ctx, delay); werr != nil {
			return res, nil
		}
	}
}

// retryableStatus reports whether a status is worth retrying.
func retryableStatus(code int) bool {
	switch code {
	case http.StatusTooManyRequests,
		http.StatusInternalServerError,
		http.StatusBadGateway,
		http.StatusServiceUnavailable,
		http.StatusGatewayTimeout:
		return true
	default:
		return false
	}
}

// backoffDelay returns the delay before the attempt after attempt.
func backoffDelay(attempt int) time.Duration {
	delay := baseRetryBackoff << attempt
	if delay > 2*time.Second {
		delay = 2 * time.Second
	}
	return delay
}

// retryAfter reads the Retry-After header of a 429 or 503 response.
func retryAfter(res *resty.Response) (time.Duration, bool) {
	if res == nil || (res.StatusCode() != http.StatusTooManyRequests && res.StatusCode() != http.StatusServiceUnavailable) {
		return 0, false
	}
	seconds, err := strconv.Atoi(strings.TrimSpace(res.Header().Get("Retry-After")))
	if err != nil || seconds <= 0 {
		return 0, false
	}
	delay := time.Duration(seconds) * time.Second
	if delay > maxRetryAfter {
		delay = maxRetryAfter
	}
	return delay, true
}

// sleepCtx waits for d, returning early when the context is done.
func sleepCtx(ctx context.Context, d time.Duration) error {
	timer := time.NewTimer(d)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// decodeAPIError turns a non-2xx response into an *apiError so the message and
// code survive. Responses that are not the API's JSON shape keep their body
// text as the message.
func decodeAPIError(res *resty.Response) error {
	apiErr := &apiError{StatusCode: res.StatusCode(), Status: res.Status()}
	if err := utils.Json.Unmarshal(res.Body(), apiErr); err != nil || strings.TrimSpace(apiErr.Message) == "" {
		apiErr.Code = ""
		apiErr.Message = strings.TrimSpace(res.String())
	}
	return apiErr
}

// listFiles returns every file of the account. The API does not paginate, so
// one request carries the whole listing.
func (d *Origrid) listFiles(ctx context.Context) ([]fileItem, error) {
	var resp listResp
	if err := d.request(ctx, http.MethodGet, "/api/v1/files", nil, nil, &resp); err != nil {
		return nil, err
	}
	return resp.Files, nil
}

// createUpload opens a presigned multipart upload session. The server picks the
// part size (64 MiB at the time of writing) and returns the upload key and id
// the part and complete calls need.
func (d *Origrid) createUpload(ctx context.Context, name string, size int64, contentType string) (*uploadCreateResp, error) {
	var resp uploadCreateResp
	if err := d.request(ctx, http.MethodPost, "/api/upload/create", nil, map[string]any{
		"name":        name,
		"size":        size,
		"contentType": contentType,
	}, &resp); err != nil {
		return nil, err
	}
	if strings.TrimSpace(resp.UploadID) == "" || strings.TrimSpace(resp.Key) == "" {
		return nil, fmt.Errorf("Origrid: upload/create returned no upload session")
	}
	return &resp, nil
}

// uploadPartURL asks for the signed URL one part is PUT to.
func (d *Origrid) uploadPartURL(ctx context.Context, created *uploadCreateResp, partNumber int) (string, error) {
	var resp uploadPartResp
	if err := d.request(ctx, http.MethodPost, "/api/upload/part", nil, map[string]any{
		"key":        created.Key,
		"uploadId":   created.UploadID,
		"partNumber": partNumber,
	}, &resp); err != nil {
		return "", err
	}
	partURL := strings.TrimSpace(resp.URL)
	if partURL == "" {
		return "", fmt.Errorf("Origrid: upload/part returned no url for part %d", partNumber)
	}
	return partURL, nil
}

// completeUpload finishes the session with the ETags of every uploaded part.
func (d *Origrid) completeUpload(ctx context.Context, created *uploadCreateResp, parts []uploadedPart) (*uploadCompleteResp, error) {
	var resp uploadCompleteResp
	if err := d.request(ctx, http.MethodPost, "/api/upload/complete", nil, map[string]any{
		"fileId":   created.FileID,
		"uploadId": created.UploadID,
		"parts":    parts,
	}, &resp); err != nil {
		return nil, err
	}
	return &resp, nil
}

// abortUpload retires an upload session the driver is giving up on, which also
// drops the "uploading" file row the session created. Best effort: it runs on a
// context of its own so a cancelled transfer still cleans up.
func (d *Origrid) abortUpload(ctx context.Context, created *uploadCreateResp) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abortUploadTimeout)
	defer cancel()
	_ = d.request(ctx, http.MethodPost, "/api/upload/abort", nil, map[string]any{
		"uploadId": created.UploadID,
		"fileId":   created.FileID,
		"key":      created.Key,
	}, nil)
}

// deleteFile removes a file; the API answers {"deleted":true}.
func (d *Origrid) deleteFile(ctx context.Context, fileID string) error {
	var resp deleteResp
	return d.request(ctx, http.MethodDelete, "/api/v1/files/"+url.PathEscape(fileID), nil, nil, &resp)
}

// parseTime parses the ISO-8601 timestamps the API returns
// ("2026-12-28T08:49:24.276Z"). An unparsable value yields the zero time.
func parseTime(value string) time.Time {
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

// joinObjectPath appends a child name to a parent path.
func joinObjectPath(parent, name string) string {
	if parent == "" || parent == "/" {
		return "/" + name
	}
	return strings.TrimSuffix(parent, "/") + "/" + name
}

// snippet trims a response body for an error message.
func snippet(body []byte) string {
	s := strings.TrimSpace(string(body))
	if len(s) > 200 {
		s = s[:200] + "..."
	}
	return s
}

// --- download page flow (mirrors the RemoteUrlTreeCustom implementation) ---

// newSessionClient builds the client the origrid.io page flow uses: it keeps
// the Cloudflare cookies a browser would keep and never follows a redirect,
// because the Location of the 302 is exactly what the driver needs. The
// transport is OpenList's own, so proxy and TLS settings still apply.
func newSessionClient() *http.Client {
	jar, _ := cookiejar.New(nil)
	client := &http.Client{
		Jar:     jar,
		Timeout: resolveTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	if base.HttpClient != nil {
		client.Transport = base.HttpClient.Transport
	}
	return client
}

// httpGetBody fetches a page or data response for the resolution flow. It sends
// the browser User-Agent origrid.io requires (a non-browser agent is answered
// with 403) and caps the body it reads.
func httpGetBody(ctx context.Context, client *http.Client, rawURL string) ([]byte, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", base.UserAgent)
	req.Header.Set("Accept", "text/html,application/xhtml+xml,application/json")
	resp, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResolveBody))
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return nil, fmt.Errorf("unexpected status %d: %s", resp.StatusCode, snippet(body))
	}
	return body, nil
}

// parseOrigridToken extracts the signed token from SvelteKit's flattened
// __data.json (nodes[].data[0].token is an index into nodes[].data), falling
// back to the "<base64>.<signature>" token shape.
func parseOrigridToken(body []byte) (string, error) {
	var root struct {
		Nodes []struct {
			Data []json.RawMessage `json:"data"`
		} `json:"nodes"`
	}
	if err := json.Unmarshal(body, &root); err != nil {
		return "", err
	}
	for _, node := range root.Nodes {
		if len(node.Data) == 0 {
			continue
		}
		var idx struct {
			Token *int `json:"token"`
		}
		if err := json.Unmarshal(node.Data[0], &idx); err != nil || idx.Token == nil {
			continue
		}
		i := *idx.Token
		if i < 0 || i >= len(node.Data) {
			continue
		}
		var token string
		if err := json.Unmarshal(node.Data[i], &token); err == nil && token != "" {
			return token, nil
		}
	}
	if m := origridTokenRe.Find(body); m != nil {
		return string(m), nil
	}
	return "", errors.New("no download token in __data.json")
}

// origridFollow requests /dl/<token> without following redirects and returns
// its Location header (the presigned storage URL). An empty result with no
// error means the server answered without redirecting.
func origridFollow(ctx context.Context, client *http.Client, dlURL string) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, dlURL, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", base.UserAgent)
	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("Origrid: download route %s failed: %w", dlURL, err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, maxResolveBody))
	location := strings.TrimSpace(resp.Header.Get("Location"))
	if location == "" {
		if resp.StatusCode >= http.StatusBadRequest {
			return "", fmt.Errorf("Origrid: download route answered %d: %s", resp.StatusCode, snippet(body))
		}
		return "", nil
	}
	if ref, err := url.Parse(dlURL); err == nil {
		if abs, err := ref.Parse(location); err == nil {
			location = abs.String()
		}
	}
	return location, nil
}

// resolveDownload runs the origrid.io page flow for a file code: fetch the
// SvelteKit data for /d/<code>, extract the signed token, then follow
// /dl/<token> to its redirect target. The R2 URL it answers is host-signed (no
// IP or User-Agent binding) and range-capable, so it can be handed to clients
// on any IP via 302. When the download route does not redirect, the route URL
// itself is returned (as RemoteUrlTreeCustom does).
func (d *Origrid) resolveDownload(ctx context.Context, code string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, resolveTimeout)
	defer cancel()

	client := newSessionClient()
	dataURL := d.apiBase() + "/d/" + url.PathEscape(code) + "/__data.json"
	body, err := httpGetBody(ctx, client, dataURL)
	if err != nil {
		return "", fmt.Errorf("Origrid: data %s: %w", dataURL, err)
	}
	token, err := parseOrigridToken(body)
	if err != nil {
		return "", fmt.Errorf("Origrid: %s: %w", code, err)
	}
	dlURL := d.apiBase() + "/dl/" + token
	location, err := origridFollow(ctx, client, dlURL)
	if err != nil {
		return "", err
	}
	if location == "" {
		return dlURL, nil
	}
	return location, nil
}
