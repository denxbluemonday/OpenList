package dosya

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/go-resty/resty/v2"
)

const (
	// defaultLinkExpiration is used when a presigned URL does not report its own
	// lifetime. The download endpoint signs for 300 seconds (X-Amz-Expires=300),
	// so the fallback stays well below that.
	defaultLinkExpiration = 4 * time.Minute
	// maxRequestAttempts bounds the attempts made for one request when the
	// server answers with a retryable status or the connection fails.
	maxRequestAttempts = 3
	// maxFolderPurgePasses bounds the DELETE calls spent purging one folder: a
	// big subtree is purged in bounded passes, answering complete=false until
	// the last one.
	maxFolderPurgePasses = 1000
	// baseRetryBackoff is the delay before the second attempt; it doubles on
	// every further attempt.
	baseRetryBackoff = 500 * time.Millisecond
	// maxRetryAfter caps how long a single Retry-After is honoured for. The
	// API sends 503 + Retry-After while a workspace is being moved between
	// storage homes, and Cloudflare sends it with 429.
	maxRetryAfter = 5 * time.Minute
	// workspaceHintHeader names the workspace a by-id request is about. The API
	// maps an id to its workspace through an index the workspace fills about a
	// second after a write, so an id this client was handed moments ago can
	// still miss; the hint lets the server look for it in the named workspace
	// instead.
	workspaceHintHeader = "X-Dosya-Workspace"
)

// apiBase returns the API base URL, defaulting to DefaultAPIBase.
func (d *Dosya) apiBase() string {
	if base := strings.TrimSuffix(strings.TrimSpace(d.apiBaseURL), "/"); base != "" {
		return base
	}
	return DefaultAPIBase
}

// byIDHeaders returns the headers every /api/files/:id and /api/folders/:id
// call carries, or nil when no workspace is known.
func (d *Dosya) byIDHeaders() map[string]string {
	ws := strings.TrimSpace(d.WorkspaceID)
	if ws == "" {
		return nil
	}
	return map[string]string{workspaceHintHeader: ws}
}

// isByIDPath reports whether an API path addresses an existing file or folder by
// id, which is what the workspace hint header is for.
func isByIDPath(path string) bool {
	return strings.HasPrefix(path, "/api/files/") || strings.HasPrefix(path, "/api/folders/")
}

// request performs an authenticated JSON request against the API. A 2xx
// response is decoded into result when it is not nil and the caller checks the
// ok flag through baseResp.Err; a non-2xx response comes back as *apiError.
//
// Transient failures (429 and 5xx, plus transport errors) are retried, so body
// must be re-readable (JSON only, never a stream).
func (d *Dosya) request(ctx context.Context, method, path string, query map[string]string, body, result any) error {
	return d.requestWithHeaders(ctx, method, path, query, nil, body, result)
}

// requestWithHeaders is request with extra request headers, used by the calls
// that carry a source modification time.
func (d *Dosya) requestWithHeaders(ctx context.Context, method, path string, query, headers map[string]string, body, result any) error {
	res, err := d.send(ctx, base.RestyClient, method, path, query, headers, body, result)
	if err != nil {
		return err
	}
	if res.IsSuccess() {
		return nil
	}
	return decodeAPIError(res)
}

// send executes a request with the given client and returns the response,
// retrying transient failures. A non-2xx status is not a Go error here: the
// caller decides what the status means (the download route answers 302).
func (d *Dosya) send(ctx context.Context, client *resty.Client, method, path string,
	query, headers map[string]string, body, result any) (*resty.Response, error) {

	for attempt := 0; ; attempt++ {
		req := client.R().
			SetContext(ctx).
			SetHeader("Accept", "application/json").
			SetHeader("Authorization", "Bearer "+strings.TrimSpace(d.APIKey))
		if isByIDPath(path) {
			for k, v := range d.byIDHeaders() {
				req.SetHeader(k, v)
			}
		}
		for k, v := range headers {
			req.SetHeader(k, v)
		}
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
			lastErr := fmt.Errorf("Dosya: request %s %s failed: %w", method, path, err)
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

// retryableStatus reports whether a status is worth retrying: too many
// requests, and the server-side failures the API documents as transient.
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

// retryAfter reads the Retry-After header of a 429 or 503 response, which the
// API sends as whole seconds.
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

// decodeAPIError turns a non-2xx response into an *apiError so callers can act
// on the machine-readable error_code rather than the message text.
func decodeAPIError(res *resty.Response) error {
	apiErr := &apiError{StatusCode: res.StatusCode(), Status: res.Status()}
	if err := utils.Json.Unmarshal(res.Body(), apiErr); err != nil || strings.TrimSpace(apiErr.Message) == "" {
		// Not the API's JSON shape (e.g. an edge response that never reached
		// the API): keep the body text so it is not lost.
		apiErr.ErrorCode = ""
		apiErr.Message = strings.TrimSpace(res.String())
	}
	return apiErr
}

// findWorkspace fills in the workspace ID when the configuration leaves it
// blank. The ID is not shown anywhere in the dosya.dev web interface, so
// requiring it would mean asking people to find it in a developer console. A
// key restricted to one workspace can only mean that one, and an account with a
// single workspace has only one possible answer; anything else genuinely has to
// be chosen, so the choices are listed in the error.
func (d *Dosya) findWorkspace(ctx context.Context) error {
	var resp workspaceListResp
	if err := d.request(ctx, http.MethodGet, "/api/workspaces", nil, nil, &resp); err != nil {
		return fmt.Errorf("Dosya: failed to list workspaces: %w", err)
	}
	if err := resp.Err("list workspaces"); err != nil {
		return err
	}
	switch len(resp.Workspaces) {
	case 0:
		return fmt.Errorf("Dosya: no workspaces found for this API key")
	case 1:
		d.WorkspaceID = strings.TrimSpace(resp.Workspaces[0].ID)
		return nil
	}
	var choices strings.Builder
	for _, w := range resp.Workspaces {
		fmt.Fprintf(&choices, "\n    %s (%s)", w.ID, w.Name)
	}
	return fmt.Errorf("Dosya: this API key can reach %d workspaces, set workspace_id to one of:%s",
		len(resp.Workspaces), choices.String())
}

// unixTime converts the Unix-seconds timestamps the API returns into a
// time.Time. A non-positive value yields the zero time.
func unixTime(v float64) time.Time {
	if v <= 0 {
		return time.Time{}
	}
	return time.Unix(int64(v), 0)
}

// modTimeOf returns the file's modification time, falling back to the creation
// time when the API has no updated_at.
func modTimeOf(f fileItem) time.Time {
	if t := unixTime(f.UpdatedAt); !t.IsZero() {
		return t
	}
	return unixTime(f.CreatedAt)
}

// joinObjectPath appends a child name to a parent path.
func joinObjectPath(parent, name string) string {
	if parent == "" || parent == "/" {
		return "/" + name
	}
	return strings.TrimSuffix(parent, "/") + "/" + name
}

// linkExpiration derives the cache lifetime of a presigned download URL from
// its X-Amz-Date/X-Amz-Expires query parameters, minus a one-minute safety
// margin, so OpenList never caches or hands out a URL that has already expired
// (the download endpoint signs for 300 seconds). A URL whose lifetime cannot be
// read gets defaultLinkExpiration; one that has already expired gets a
// non-positive duration, which keeps it out of the cache.
func linkExpiration(rawURL string) *time.Duration {
	ttl := defaultLinkExpiration
	if parsed, err := url.Parse(rawURL); err == nil {
		q := parsed.Query()
		if signed, err := time.Parse("20060102T150405Z", q.Get("X-Amz-Date")); err == nil {
			if seconds, err := strconv.ParseInt(q.Get("X-Amz-Expires"), 10, 64); err == nil && seconds > 0 {
				ttl = time.Until(signed.Add(time.Duration(seconds)*time.Second)) - time.Minute
			}
		}
	}
	return &ttl
}

// --- write helpers ---

// isConcurrentUploadLimit reports whether err is the API refusing an upload
// because the workspace's concurrent upload limit is reached.
func isConcurrentUploadLimit(err error) bool {
	var apiErr *apiError
	return errors.As(err, &apiErr) && apiErr.ErrorCode == "concurrent_upload_limit"
}

// dirRef splits a directory object into its provider id and its path. A nil
// directory - or the workspace root - has an empty id.
func dirRef(dir model.Obj) (id string, path string) {
	path = "/"
	if dir == nil {
		return "", path
	}
	id = strings.TrimSpace(dir.GetID())
	if p := strings.TrimSpace(dir.GetPath()); p != "" {
		path = p
	}
	return id, path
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

// createFolder creates a folder under parentID ("" for the workspace root).
func (d *Dosya) createFolder(ctx context.Context, name, parentID string) (*createFolderResp, error) {
	body := map[string]any{
		"workspace_id": d.WorkspaceID,
		"name":         name,
	}
	if parentID != "" {
		body["parent_id"] = parentID
	}
	var resp createFolderResp
	if err := d.request(ctx, http.MethodPost, "/api/folders", nil, body, &resp); err != nil {
		return nil, err
	}
	if err := resp.Err("create folder"); err != nil {
		return nil, err
	}
	return &resp, nil
}

// renameFolder renames a folder.
func (d *Dosya) renameFolder(ctx context.Context, folderID, newName string) error {
	var resp baseResp
	if err := d.request(ctx, http.MethodPut, "/api/folders/"+url.PathEscape(folderID)+"/rename",
		nil, map[string]any{"name": newName}, &resp); err != nil {
		return err
	}
	return resp.Err("rename folder")
}

// renameFile renames a file.
func (d *Dosya) renameFile(ctx context.Context, fileID, newName string) error {
	var resp baseResp
	if err := d.request(ctx, http.MethodPut, "/api/files/"+url.PathEscape(fileID)+"/rename",
		nil, map[string]any{"name": newName}, &resp); err != nil {
		return err
	}
	return resp.Err("rename file")
}

// moveFolder moves a folder under parentID ("" for the workspace root). The
// destination is sent explicitly for the root, where null means the workspace
// root.
func (d *Dosya) moveFolder(ctx context.Context, folderID, parentID string) error {
	body := map[string]any{"parent_id": nil}
	if parentID != "" {
		body["parent_id"] = parentID
	}
	var resp baseResp
	if err := d.request(ctx, http.MethodPut, "/api/folders/"+url.PathEscape(folderID)+"/move",
		nil, body, &resp); err != nil {
		return err
	}
	return resp.Err("move folder")
}

// moveFile moves a file into folderID ("" for the workspace root).
func (d *Dosya) moveFile(ctx context.Context, fileID, folderID string) error {
	body := map[string]any{"folder_id": nil}
	if folderID != "" {
		body["folder_id"] = folderID
	}
	var resp baseResp
	if err := d.request(ctx, http.MethodPut, "/api/files/"+url.PathEscape(fileID)+"/move",
		nil, body, &resp); err != nil {
		return err
	}
	return resp.Err("move file")
}

// copyFile copies a file into folderID ("" for the workspace root) under name.
func (d *Dosya) copyFile(ctx context.Context, fileID, folderID, name string) (*copyFileResp, error) {
	body := map[string]any{"name": name}
	if folderID != "" {
		body["folder_id"] = folderID
	}
	var resp copyFileResp
	if err := d.request(ctx, http.MethodPost, "/api/files/"+url.PathEscape(fileID)+"/copy",
		nil, body, &resp); err != nil {
		return nil, err
	}
	if err := resp.Err("copy file"); err != nil {
		return nil, err
	}
	return &resp, nil
}

// deleteFile permanently removes a file.
//
// ?permanent=1 trashes and purges it in one request on today's API. A server
// that predates the flag only trashes the file and answers permanent=false, so
// a second DELETE on the now trashed file purges it.
func (d *Dosya) deleteFile(ctx context.Context, fileID string) error {
	query := map[string]string{"permanent": "1"}
	path := "/api/files/" + url.PathEscape(fileID)
	var resp deleteFileResp
	if err := d.request(ctx, http.MethodDelete, path, query, nil, &resp); err != nil {
		return err
	}
	if err := resp.Err("delete file"); err != nil {
		return err
	}
	if resp.Permanent {
		return nil
	}
	// Answered into its own value so a field the second response omits cannot
	// be read off the first.
	var purge deleteFileResp
	if err := d.request(ctx, http.MethodDelete, path, query, nil, &purge); err != nil {
		return err
	}
	return purge.Err("permanently delete file")
}

// deleteFolder permanently removes a folder and everything in it. A big subtree
// is purged in bounded passes (complete=false), so the request is repeated until
// the purge is complete.
func (d *Dosya) deleteFolder(ctx context.Context, folderID string) error {
	query := map[string]string{"permanent": "1"}
	path := "/api/folders/" + url.PathEscape(folderID)
	for pass := 0; pass < maxFolderPurgePasses; pass++ {
		var resp deleteFolderResp
		if err := d.request(ctx, http.MethodDelete, path, query, nil, &resp); err != nil {
			return err
		}
		if err := resp.Err("delete folder"); err != nil {
			return err
		}
		if resp.Permanent && resp.Complete {
			return nil
		}
	}
	return fmt.Errorf("Dosya: purge of folder %s still incomplete after %d passes", folderID, maxFolderPurgePasses)
}
