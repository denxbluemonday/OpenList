package mocha

import (
	"context"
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
)

// defaultMultipartPartSize is used when the API does not report a part size.
const defaultMultipartPartSize = 50 * 1024 * 1024

// Put uploads stream into dstDir using the documented Mocha multipart flow
// (init -> presigned/part -> complete, with abort on failure). The account's
// storage nodes do not accept a single-request upload ("No storage nodes
// available"), so multipart is used unconditionally.
func (d *Mocha) Put(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress) (model.Obj, error) {
	if stream == nil {
		return nil, fmt.Errorf("Mocha: file stream is nil")
	}
	name := strings.TrimSpace(stream.GetName())
	if name == "" {
		return nil, fmt.Errorf("Mocha: empty file name")
	}
	if up == nil {
		up = func(float64) {}
	}

	size := stream.GetSize()
	if size < 0 {
		if _, err := stream.CacheFullAndWriter(nil, nil); err != nil {
			return nil, fmt.Errorf("Mocha: failed to cache stream: %w", err)
		}
		size = stream.GetSize()
		if size < 0 {
			return nil, fmt.Errorf("Mocha: failed to determine stream size")
		}
	}

	mime := strings.TrimSpace(stream.GetMimetype())
	if mime == "" {
		mime = "application/octet-stream"
	}
	dstPath := d.dirPathOf(dstDir)

	init, err := d.multipartInit(ctx, name, size, mime, dstPath)
	if err != nil {
		return nil, err
	}

	parts, err := d.uploadParts(ctx, init, name, dstPath, stream, size, up)
	if err != nil {
		d.multipartAbort(ctx, init, name, dstPath, partNumbersOf(parts))
		return nil, err
	}

	file, err := d.multipartComplete(ctx, init, name, dstPath, size, mime, parts)
	if err != nil {
		d.multipartAbort(ctx, init, name, dstPath, partNumbersOf(parts))
		return nil, err
	}

	return &model.Object{
		ID:       strings.TrimSpace(file.ID),
		Path:     joinObjectPath(dstPath, name),
		Name:     name,
		Size:     size,
		Modified: time.Now(),
		IsFolder: false,
	}, nil
}

// multipartInit starts an upload session.
func (d *Mocha) multipartInit(ctx context.Context, name string, size int64, mime, path string) (*multipartInitResp, error) {
	var resp multipartInitResp
	if err := d.request(ctx, http.MethodPost, "/api/files/multipart/init", nil, map[string]any{
		"originalName": name,
		"size":         size,
		"mimeType":     mime,
		"path":         path,
	}, &resp); err != nil {
		return nil, fmt.Errorf("Mocha: failed to start upload: %w", err)
	}
	if strings.TrimSpace(resp.UploadID) == "" || strings.TrimSpace(resp.Key) == "" || strings.TrimSpace(resp.NodeID) == "" {
		return nil, fmt.Errorf("Mocha: multipart/init returned incomplete data")
	}
	return &resp, nil
}

// uploadParts uploads the stream in chunks and returns the resulting part
// list. On error the parts uploaded so far are returned for the abort call.
func (d *Mocha) uploadParts(ctx context.Context, init *multipartInitResp, name, path string,
	stream model.FileStreamer, size int64, up driver.UpdateProgress) ([]uploadPart, error) {

	chunkSize := init.DirectPartSizeBytes
	if !init.DirectPartUpload || chunkSize <= 0 {
		chunkSize = init.PartSizeBytes
	}
	if chunkSize <= 0 {
		chunkSize = defaultMultipartPartSize
	}

	// A single progress-aware, rate-limited reader over the whole stream; each
	// part reads through an io.LimitReader so progress stays cumulative.
	reader := driver.NewLimitedUploadStream(ctx, &driver.ReaderUpdatingProgress{
		Reader:         stream,
		UpdateProgress: up,
	})

	parts := make([]uploadPart, 0)
	remaining := size
	for partNumber := 1; ; partNumber++ {
		partSize := remaining
		if partSize > chunkSize {
			partSize = chunkSize
		}
		etag, err := d.uploadPart(ctx, init, name, path, partNumber, io.LimitReader(reader, partSize), partSize)
		if err != nil {
			return parts, err
		}
		parts = append(parts, uploadPart{PartNumber: partNumber, ETag: etag})
		remaining -= partSize
		if remaining <= 0 {
			break
		}
	}
	return parts, nil
}

// uploadPart uploads a single part, either through a presigned S3 URL
// (directPartUpload) or the deprecated relay endpoint.
func (d *Mocha) uploadPart(ctx context.Context, init *multipartInitResp, name, path string,
	partNumber int, body io.Reader, size int64) (string, error) {

	if init.DirectPartUpload {
		var pre multipartPresignedResp
		if err := d.request(ctx, http.MethodPost, "/api/files/multipart/presigned", nil, map[string]any{
			"uploadId":     init.UploadID,
			"key":          init.Key,
			"nodeId":       init.NodeID,
			"originalName": name,
			"path":         path,
			"partNumbers":  []int{partNumber},
		}, &pre); err != nil {
			return "", fmt.Errorf("Mocha: failed to presign part %d: %w", partNumber, err)
		}
		partURL := ""
		for _, u := range pre.URLs {
			if u.PartNumber == partNumber {
				partURL = strings.TrimSpace(u.URL)
				break
			}
		}
		if partURL == "" {
			return "", fmt.Errorf("Mocha: no presigned url for part %d", partNumber)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, partURL, body)
		if err != nil {
			return "", err
		}
		req.ContentLength = size
		req.Header.Set("Content-Type", "application/octet-stream")
		res, err := base.HttpClient.Do(req)
		if err != nil {
			return "", fmt.Errorf("Mocha: failed to upload part %d: %w", partNumber, err)
		}
		defer res.Body.Close()
		_, _ = io.Copy(io.Discard, res.Body)
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			return "", fmt.Errorf("Mocha: part %d upload failed with status %d", partNumber, res.StatusCode)
		}
		etag := strings.TrimSpace(res.Header.Get("ETag"))
		if etag == "" {
			return "", fmt.Errorf("Mocha: part %d returned no ETag", partNumber)
		}
		return etag, nil
	}

	// Deprecated relay endpoint (used when the node cannot upload parts directly).
	values := url.Values{}
	values.Set("uploadId", init.UploadID)
	values.Set("key", init.Key)
	values.Set("nodeId", init.NodeID)
	values.Set("originalName", name)
	values.Set("path", path)
	values.Set("partNumber", strconv.Itoa(partNumber))
	req, err := http.NewRequestWithContext(ctx, http.MethodPut,
		DefaultAPIBase+"/api/files/multipart/part?"+values.Encode(), body)
	if err != nil {
		return "", err
	}
	req.ContentLength = size
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(d.APIKey))
	res, err := base.HttpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("Mocha: failed to upload part %d: %w", partNumber, err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", fmt.Errorf("Mocha: part %d upload failed with status %d: %s", partNumber, res.StatusCode, strings.TrimSpace(string(raw)))
	}
	var rr relayPartResp
	if err := utils.Json.Unmarshal(raw, &rr); err != nil {
		return "", fmt.Errorf("Mocha: failed to decode part response: %w", err)
	}
	if strings.TrimSpace(rr.ETag) == "" {
		return "", fmt.Errorf("Mocha: part %d returned no etag", partNumber)
	}
	return strings.TrimSpace(rr.ETag), nil
}

// multipartComplete finishes the upload and returns the created file entry.
func (d *Mocha) multipartComplete(ctx context.Context, init *multipartInitResp, name, path string,
	size int64, mime string, parts []uploadPart) (fileEntry, error) {

	var resp multipartCompleteResp
	if err := d.request(ctx, http.MethodPost, "/api/files/multipart/complete", nil, map[string]any{
		"uploadId":     init.UploadID,
		"key":          init.Key,
		"nodeId":       init.NodeID,
		"originalName": name,
		"path":         path,
		"size":         size,
		"mimeType":     mime,
		"parts":        parts,
	}, &resp); err != nil {
		return fileEntry{}, fmt.Errorf("Mocha: failed to complete upload: %w", err)
	}
	if strings.TrimSpace(resp.File.ID) == "" {
		return fileEntry{}, fmt.Errorf("Mocha: multipart/complete returned no file id")
	}
	return resp.File, nil
}

// multipartAbort cleans up an upload session. It is best-effort.
func (d *Mocha) multipartAbort(ctx context.Context, init *multipartInitResp, name, path string, partNumbers []int) {
	if init == nil {
		return
	}
	if partNumbers == nil {
		partNumbers = []int{}
	}
	_ = d.request(context.WithoutCancel(ctx), http.MethodPost, "/api/files/multipart/abort", nil, map[string]any{
		"uploadId":     init.UploadID,
		"key":          init.Key,
		"nodeId":       init.NodeID,
		"originalName": name,
		"path":         path,
		"partNumbers":  partNumbers,
	}, nil)
}

// partNumbersOf extracts the part numbers from an uploaded part list.
func partNumbersOf(parts []uploadPart) []int {
	numbers := make([]int, 0, len(parts))
	for _, p := range parts {
		numbers = append(numbers, p.PartNumber)
	}
	return numbers
}
