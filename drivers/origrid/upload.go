package origrid

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"golang.org/x/sync/errgroup"
)

const (
	// defaultPartSize is used when the server does not report a part size. The
	// server currently answers 64 MiB.
	defaultPartSize = 64 << 20
	// abortUploadTimeout bounds the abort of an upload the driver is giving up
	// on, which runs outside the transfer's context so a cancelled transfer
	// still cleans up.
	abortUploadTimeout = 10 * time.Second
	// maxUploadParts bounds the part count so a bogus size or part size from the
	// server cannot spin up an endless loop.
	maxUploadParts = 10000
)

// Put uploads stream into the flat account.
//
// Every upload is a presigned multipart session: create picks the part size
// (64 MiB today), each part asks for its own signed URL and PUTs its bytes
// straight to storage, and complete closes the session with the part ETags. A
// session the driver gives up on is aborted, which also drops the "uploading"
// file row the session created. An upload whose name is already taken becomes a
// new file of that name; the provider allows it.
func (d *Origrid) Put(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress) (obj model.Obj, err error) {
	if stream == nil {
		return nil, fmt.Errorf("Origrid: file stream is nil")
	}
	name := strings.TrimSpace(stream.GetName())
	if name == "" {
		return nil, fmt.Errorf("Origrid: empty file name")
	}
	if up == nil {
		up = func(float64) {}
	}

	// upload/create needs the byte count up front, and the provider refuses an
	// empty upload ("Invalid upload request.").
	size := stream.GetSize()
	if size < 0 {
		if _, err := stream.CacheFullAndWriter(nil, nil); err != nil {
			return nil, fmt.Errorf("Origrid: failed to cache stream: %w", err)
		}
		size = stream.GetSize()
		if size < 0 {
			return nil, fmt.Errorf("Origrid: failed to determine stream size")
		}
	}
	if size == 0 {
		return nil, fmt.Errorf("Origrid: empty files are not supported by the provider")
	}

	mime := strings.TrimSpace(stream.GetMimetype())
	if mime == "" {
		mime = "application/octet-stream"
	}
	modTime := stream.ModTime()

	created, err := d.createUpload(ctx, name, size, mime)
	if err != nil {
		return nil, fmt.Errorf("Origrid: failed to start upload: %w", err)
	}
	defer func() {
		if err != nil {
			d.abortUpload(ctx, created)
		}
	}()

	partSize := created.PartSize
	if partSize <= 0 {
		partSize = defaultPartSize
	}
	totalParts := int((size + partSize - 1) / partSize)
	if totalParts < 1 {
		totalParts = 1
	}
	if totalParts > maxUploadParts {
		return nil, fmt.Errorf("Origrid: %d parts exceed the %d-part limit", totalParts, maxUploadParts)
	}

	parts, err := d.uploadParts(ctx, created, stream, size, partSize, totalParts, up)
	if err != nil {
		return nil, err
	}
	resp, err := d.completeUpload(ctx, created, parts)
	if err != nil {
		return nil, fmt.Errorf("Origrid: failed to complete upload: %w", err)
	}

	id := strings.TrimSpace(resp.ID)
	if id == "" {
		id = strings.TrimSpace(created.FileID)
	}
	modified := modTime
	if modified.IsZero() {
		modified = time.Now()
	}
	return &model.Object{
		ID:       id,
		Path:     joinObjectPath("/", name),
		Name:     name,
		Size:     size,
		Modified: modified,
		IsFolder: false,
	}, nil
}

// countingReader counts the bytes read through it, so a source that ends early
// is reported instead of being stored as a short object.
type countingReader struct {
	r io.Reader
	n int64
}

func (c *countingReader) Read(p []byte) (int, error) {
	n, err := c.r.Read(p)
	c.n += int64(n)
	return n, err
}

// uploadParts reads the source part by part and uploads them concurrently. A
// part is only read once a buffer is free, so at most UploadConcurrency parts
// are held in memory.
func (d *Origrid) uploadParts(ctx context.Context, created *uploadCreateResp, stream model.FileStreamer,
	size, partSize int64, totalParts int, up driver.UpdateProgress) ([]uploadedPart, error) {

	concurrency := int(d.UploadConcurrency)
	if concurrency < 1 {
		concurrency = 1
	}
	reader := &countingReader{r: driver.NewLimitedUploadStream(ctx, &driver.ReaderUpdatingProgress{
		Reader:         stream,
		UpdateProgress: up,
	})}

	parts := make([]uploadedPart, totalParts)

	// Buffers are handed out lazily: one is allocated up front and another for
	// each part in flight, up to the concurrency limit.
	buffers := make(chan []byte, concurrency)
	buffers <- make([]byte, partSize)
	allocated := 1
	getBuffer := func(ctx context.Context) []byte {
		select {
		case buf := <-buffers:
			return buf
		default:
			if allocated < concurrency {
				allocated++
				return make([]byte, partSize)
			}
			select {
			case buf := <-buffers:
				return buf
			case <-ctx.Done():
				return nil
			}
		}
	}

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	g, gCtx := errgroup.WithContext(ctx)
	var readErr error
	for partNum := 1; partNum <= totalParts; partNum++ {
		buf := getBuffer(gCtx)
		if buf == nil {
			break // a part failed; its error comes back from Wait
		}
		current := partSize
		if partNum == totalParts {
			current = size - partSize*int64(totalParts-1)
		}
		part := buf[:current]
		if _, err := io.ReadFull(reader, part); err != nil {
			if err == io.EOF || err == io.ErrUnexpectedEOF {
				readErr = fmt.Errorf("Origrid: expected %d bytes in input, but got %d: %w", size, reader.n, io.ErrUnexpectedEOF)
			} else {
				readErr = fmt.Errorf("Origrid: failed to read part %d: %w", partNum, err)
			}
			cancel()
			break
		}
		g.Go(func() error {
			defer func() { buffers <- buf }()
			etag, err := d.uploadPart(gCtx, created, partNum, part)
			if err != nil {
				return err
			}
			parts[partNum-1] = uploadedPart{PartNumber: partNum, ETag: etag}
			return nil
		})
	}
	err := g.Wait()
	if readErr != nil {
		return nil, readErr
	}
	if err != nil {
		return nil, err
	}
	return parts, nil
}

// uploadPart uploads one part: it asks the API for a presigned part URL and PUTs
// the bytes to it. Every attempt asks for a fresh URL, since a signed URL is
// time-limited and the part is already in memory so it can be resent whole.
func (d *Origrid) uploadPart(ctx context.Context, created *uploadCreateResp, partNumber int, part []byte) (string, error) {
	var lastErr error
	for attempt := 0; attempt < maxRequestAttempts; attempt++ {
		if attempt > 0 {
			if werr := sleepCtx(ctx, backoffDelay(attempt-1)); werr != nil {
				return "", lastErr
			}
		}
		partURL, err := d.uploadPartURL(ctx, created, partNumber)
		if err != nil {
			lastErr = fmt.Errorf("Origrid: failed to sign part %d: %w", partNumber, err)
			if ctx.Err() != nil || !retryableError(err) {
				return "", lastErr
			}
			continue
		}
		etag, err := d.putPart(ctx, partURL, part)
		if err == nil {
			return etag, nil
		}
		lastErr = fmt.Errorf("Origrid: failed to upload part %d: %w", partNumber, err)
		if ctx.Err() != nil || !retryableError(err) {
			return "", lastErr
		}
	}
	return "", lastErr
}

// putPart PUTs a part to its presigned URL and returns the storage ETag, without
// its quotes. No Authorization header is sent: the URL carries its own
// signature, and R2 rejects a request that has two auth mechanisms.
func (d *Origrid) putPart(ctx context.Context, partURL string, part []byte) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, partURL, bytes.NewReader(part))
	if err != nil {
		return "", err
	}
	req.ContentLength = int64(len(part))
	req.Header.Set("Content-Type", "application/octet-stream")
	res, err := base.HttpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(res.Body, maxResolveBody))
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		apiErr := &apiError{StatusCode: res.StatusCode, Status: res.Status}
		if utils.Json.Unmarshal(body, apiErr) != nil || strings.TrimSpace(apiErr.Message) == "" {
			apiErr.Code = ""
			apiErr.Message = strings.TrimSpace(string(body))
		}
		return "", apiErr
	}
	etag := strings.Trim(strings.TrimSpace(res.Header.Get("ETag")), `"`)
	if etag == "" {
		return "", fmt.Errorf("no ETag in the part upload response")
	}
	return etag, nil
}

// retryableError reports whether err is worth another attempt: a transport
// failure or an API status the driver retries (429/5xx).
func retryableError(err error) bool {
	var apiErr *apiError
	if errors.As(err, &apiErr) {
		return retryableStatus(apiErr.StatusCode)
	}
	return true
}
