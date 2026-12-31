package dosya

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"golang.org/x/sync/errgroup"
)

const (
	// sourceMTimeHeader is the request header the upload endpoints read to set a
	// file's modification time (Unix seconds).
	sourceMTimeHeader = "x-dosya-source-mtime"
	// abortUploadTimeout bounds the abort of a session the driver is giving up
	// on, which runs outside the transfer's context so a cancelled transfer
	// still sends it.
	abortUploadTimeout = 10 * time.Second
)

var (
	// concurrentUploadRetryDelay is how long to wait before retrying an upload
	// whose init was refused because the workspace's concurrent upload slots
	// are busy, and concurrentUploadWaitMax how long to keep waiting overall. The
	// server marks idle sessions failed after 10 minutes, so waiting that long
	// guarantees progress unless the workspace really is saturated.
	concurrentUploadRetryDelay = 5 * time.Second
	concurrentUploadWaitMax    = 10 * time.Minute
)

// Put uploads stream into dstDir.
//
// A file small enough for a single request goes up in one PUT; a bigger one
// uses the multipart layout the server picks at init, with part 1 sent on its
// own and the rest concurrently. A session the driver gives up on is aborted so
// the workspace gets its upload slot back. An upload whose name is already
// taken in the destination folder becomes a new version of that file, so there
// is nothing to delete first.
func (d *Dosya) Put(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress) (obj model.Obj, err error) {
	if stream == nil {
		return nil, fmt.Errorf("Dosya: file stream is nil")
	}
	name := strings.TrimSpace(stream.GetName())
	if name == "" {
		return nil, fmt.Errorf("Dosya: empty file name")
	}
	if up == nil {
		up = func(float64) {}
	}

	// upload/init needs the byte count up front, and the server stores no
	// zero-length object.
	size := stream.GetSize()
	if size < 0 {
		if _, err := stream.CacheFullAndWriter(nil, nil); err != nil {
			return nil, fmt.Errorf("Dosya: failed to cache stream: %w", err)
		}
		size = stream.GetSize()
		if size < 0 {
			return nil, fmt.Errorf("Dosya: failed to determine stream size")
		}
	}
	if size == 0 {
		return nil, fmt.Errorf("Dosya: empty files are not supported by the provider")
	}

	dstID, dstPath := dirRef(dstDir)
	mime := strings.TrimSpace(stream.GetMimetype())
	if mime == "" {
		mime = "application/octet-stream"
	}
	modTime := stream.ModTime()

	init, err := d.initUpload(ctx, name, size, mime, dstID)
	if err != nil {
		return nil, err
	}
	// A session abandoned here holds one of the workspace's upload slots until
	// the server's sweep retires it, and a retry opens a fresh session rather
	// than resuming this one.
	defer func() {
		if err != nil {
			d.abortUpload(ctx, init.SessionID)
		}
	}()

	// Count what the source actually supplies, so a source that ends early is
	// reported instead of being stored as a truncated file. The limiter applies
	// the server upload speed limit as well.
	counter := &countingReader{r: driver.NewLimitedUploadStream(ctx, &driver.ReaderUpdatingProgress{
		Reader:         stream,
		UpdateProgress: up,
	})}

	if init.Resumable == nil {
		// Single-shot upload (one PUT, no resumable). It is deliberately not
		// retried below: the body is a stream that cannot be rewound, so a
		// low-level retry would send whatever is left of it - nothing - and the
		// server would store that as an empty file.
		var resp *uploadCompleteResp
		resp, err = d.uploadSmallFile(ctx, init.SessionID, counter, size, modTime)
		if err != nil {
			return nil, err
		}
		if got := counter.n; got != size {
			return nil, fmt.Errorf("Dosya: expected %d bytes in input, but got %d: %w", size, got, io.ErrUnexpectedEOF)
		}
		return objectFromUpload(resp, name, size, dstPath, modTime), nil
	}

	partSize := init.Resumable.PartSize
	totalParts := init.Resumable.TotalParts
	// Both bounds matter: partSize*(totalParts-1) >= size means a part would
	// have nothing to carry, and size > partSize*totalParts means the last part
	// is bigger than partSize, which would slice past its buffer.
	if partSize <= 0 || totalParts <= 0 || partSize*int64(totalParts-1) >= size || size > partSize*int64(totalParts) {
		return nil, fmt.Errorf("Dosya: invalid multipart layout from server: %d parts of %d bytes for %d bytes", totalParts, partSize, size)
	}
	if err = d.uploadParts(ctx, counter, init.SessionID, size, partSize, totalParts); err != nil {
		return nil, err
	}
	var resp *uploadCompleteResp
	resp, err = d.completeUpload(ctx, init.SessionID, modTime)
	if err != nil {
		return nil, err
	}
	return objectFromUpload(resp, name, size, dstPath, modTime), nil
}

// objectFromUpload builds the object an upload returned. The single-shot
// response omits updated_at, so the modification time is taken from what was
// sent - the server stores the source-mtime header - and only falls back to the
// create time when the caller had none.
func objectFromUpload(resp *uploadCompleteResp, name string, size int64, dirPath string, modTime time.Time) model.Obj {
	modified := modTime
	if modified.IsZero() {
		modified = unixTime(resp.File.CreatedAt)
	}
	if modified.IsZero() {
		modified = time.Now()
	}
	obj := &model.Object{
		ID:       strings.TrimSpace(resp.File.ID),
		Path:     joinObjectPath(dirPath, name),
		Name:     name,
		Size:     size,
		Modified: modified,
	}
	// SHA-256 of the bytes: present for a single-shot upload, empty for a
	// multipart one (the server never re-reads the parts to hash them).
	if h := strings.TrimSpace(resp.File.ContentHash); h != "" {
		obj.HashInfo = utils.NewHashInfo(utils.SHA256, h)
	}
	return obj
}

// countingReader counts the bytes read through it.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// streamRequest sends a request whose body is a stream, with an explicit
// Content-Length and no retry, and decodes the JSON response into out. Uploads
// use it because the body cannot be rewound for a retry.
func (d *Dosya) streamRequest(ctx context.Context, method, path string, body io.Reader, contentLength int64, headers map[string]string, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, d.apiBase()+path, body)
	if err != nil {
		return err
	}
	req.ContentLength = contentLength
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(d.APIKey))
	for k, v := range headers {
		req.Header.Set(k, v)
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
		apiErr := &apiError{StatusCode: res.StatusCode, Status: res.Status}
		if utils.Json.Unmarshal(raw, apiErr) != nil || strings.TrimSpace(apiErr.Message) == "" {
			apiErr.ErrorCode = ""
			apiErr.Message = strings.TrimSpace(string(raw))
		}
		return apiErr
	}
	if out != nil {
		if err := utils.Json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("Dosya: failed to decode response of %s: %w", path, err)
		}
	}
	return nil
}

// modTimeHeaders returns the source modification time header, or nil when there
// is nothing plausible to send.
func modTimeHeaders(modTime time.Time) map[string]string {
	if modTime.IsZero() {
		return nil
	}
	return map[string]string{sourceMTimeHeader: strconv.FormatInt(modTime.Unix(), 10)}
}

// uploadSmallFile uploads the whole file in one PUT.
func (d *Dosya) uploadSmallFile(ctx context.Context, sessionID string, body io.Reader, size int64, modTime time.Time) (*uploadCompleteResp, error) {
	headers := map[string]string{"Content-Type": "application/octet-stream"}
	for k, v := range modTimeHeaders(modTime) {
		headers[k] = v
	}
	var resp uploadCompleteResp
	if err := d.streamRequest(ctx, http.MethodPut, "/api/upload/"+url.PathEscape(sessionID), body, size, headers, &resp); err != nil {
		return nil, fmt.Errorf("Dosya: failed to upload file: %w", err)
	}
	if err := resp.Err("upload file"); err != nil {
		return nil, err
	}
	return &resp, nil
}

// uploadPart uploads one part of a multipart upload. The part is already in
// memory, so every attempt gets a fresh reader and a retry resends all of it.
func (d *Dosya) uploadPart(ctx context.Context, sessionID string, partNumber int, part []byte) (*uploadPartResp, error) {
	path := "/api/upload/" + url.PathEscape(sessionID) + "/part/" + strconv.Itoa(partNumber)
	headers := map[string]string{"Content-Type": "application/octet-stream"}
	var lastErr error
	for attempt := 0; attempt < maxRequestAttempts; attempt++ {
		if attempt > 0 {
			if werr := sleepCtx(ctx, backoffDelay(attempt-1)); werr != nil {
				return nil, lastErr
			}
		}
		var resp uploadPartResp
		err := d.streamRequest(ctx, http.MethodPut, path, bytes.NewReader(part), int64(len(part)), headers, &resp)
		if err == nil {
			if err := resp.Err(fmt.Sprintf("upload part %d", partNumber)); err != nil {
				return nil, err
			}
			return &resp, nil
		}
		lastErr = fmt.Errorf("Dosya: failed to upload part %d: %w", partNumber, err)
		var apiErr *apiError
		if errors.As(err, &apiErr) && !retryableStatus(apiErr.StatusCode) {
			return nil, lastErr
		}
		if ctx.Err() != nil {
			return nil, lastErr
		}
	}
	return nil, lastErr
}

// uploadParts reads the source part by part and uploads them.
//
// Part 1 goes on its own: the server creates the multipart upload behind it, so
// parts sent before it has finished would each start an upload of their own.
// The rest go out UploadConcurrency at a time. A part is only read from the
// source once a buffer is free, so at most that many parts are held in memory,
// and a short source is caught by the reader before the part it could not fill
// is sent.
func (d *Dosya) uploadParts(ctx context.Context, in *countingReader, sessionID string, size, partSize int64, totalParts int) error {
	concurrency := int(d.UploadConcurrency)
	if concurrency < 1 {
		concurrency = 1
	}
	readPart := func(buf []byte, partNum int) ([]byte, error) {
		current := partSize
		if partNum == totalParts {
			current = size - partSize*int64(totalParts-1)
		}
		part := buf[:current]
		if _, err := io.ReadFull(in, part); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				return nil, fmt.Errorf("Dosya: expected %d bytes in input, but got %d: %w", size, in.n, io.ErrUnexpectedEOF)
			}
			return nil, fmt.Errorf("Dosya: failed to read part %d: %w", partNum, err)
		}
		return part, nil
	}

	buffers := make(chan []byte, concurrency)
	buffers <- make([]byte, partSize)
	allocated := 1

	first := <-buffers
	part, err := readPart(first, 1)
	if err != nil {
		return err
	}
	if _, err := d.uploadPart(ctx, sessionID, 1, part); err != nil {
		return err
	}
	buffers <- first

	// A failed read has to take the parts already in flight down with it, or
	// they upload to completion while the error waits on Wait.
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	g, gCtx := errgroup.WithContext(ctx)
	var readErr error
	for partNum := 2; partNum <= totalParts; partNum++ {
		var buf []byte
		select {
		case buf = <-buffers:
		default:
			if allocated < concurrency {
				buf = make([]byte, partSize)
				allocated++
			} else {
				select {
				case buf = <-buffers:
				case <-gCtx.Done():
				}
			}
		}
		if buf == nil {
			break // a part failed; its error comes back from Wait
		}
		part, err := readPart(buf, partNum)
		if err != nil {
			readErr = err
			cancel()
			break
		}
		g.Go(func() error {
			defer func() { buffers <- buf }()
			_, err := d.uploadPart(gCtx, sessionID, partNum, part)
			return err
		})
	}
	err = g.Wait()
	if readErr != nil {
		return readErr
	}
	return err
}

// initUpload opens an upload session.
//
// The workspace caps the number of uploads in flight and refuses
// /api/upload/init past that cap with a 400 carrying error_code
// "concurrent_upload_limit", which is documented as an error to wait on: slots
// free as uploads finish, and idle sessions are failed by the server after 10
// minutes. A 400 is outside the retryable statuses, so the wait lives here.
func (d *Dosya) initUpload(ctx context.Context, fileName string, size int64, mimeType, folderID string) (*uploadInitResp, error) {
	body := map[string]any{
		"workspace_id": d.WorkspaceID,
		"file_name":    fileName,
		"file_size":    size,
		"mime_type":    mimeType,
	}
	if folderID != "" {
		body["folder_id"] = folderID
	}

	deadline := time.Now().Add(concurrentUploadWaitMax)
	for {
		var resp uploadInitResp
		err := d.request(ctx, http.MethodPost, "/api/upload/init", nil, body, &resp)
		if err == nil {
			if err := resp.Err("init upload"); err != nil {
				return nil, err
			}
			return &resp, nil
		}
		if !isConcurrentUploadLimit(err) || time.Now().After(deadline) {
			return nil, fmt.Errorf("Dosya: failed to init upload: %w", err)
		}
		select {
		case <-ctx.Done():
			return nil, fmt.Errorf("Dosya: failed to init upload: %w", ctx.Err())
		case <-time.After(concurrentUploadRetryDelay):
		}
	}
}

// completeUpload finalizes a multipart upload.
func (d *Dosya) completeUpload(ctx context.Context, sessionID string, modTime time.Time) (*uploadCompleteResp, error) {
	var resp uploadCompleteResp
	if err := d.requestWithHeaders(ctx, http.MethodPost,
		"/api/upload/"+url.PathEscape(sessionID)+"/complete", nil, modTimeHeaders(modTime), nil, &resp); err != nil {
		return nil, fmt.Errorf("Dosya: failed to complete upload: %w", err)
	}
	if err := resp.Err("complete upload"); err != nil {
		return nil, err
	}
	return &resp, nil
}

// abortUpload retires an upload session the driver is giving up on.
//
// Best effort: the server reclaims an abandoned session itself, so a failure
// here costs only the slot the wait would have cost anyway and is not worth
// failing an upload over. It runs on a context of its own so a cancelled
// transfer still gives its slot back rather than leaving it to the sweep.
func (d *Dosya) abortUpload(ctx context.Context, sessionID string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), abortUploadTimeout)
	defer cancel()
	_ = d.request(ctx, http.MethodDelete, "/api/upload/"+url.PathEscape(sessionID), nil, nil, nil)
}
