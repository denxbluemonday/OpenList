package fastt

import (
	"context"
	"encoding/base64"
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
)

// defaultChunkSize caps each tus PATCH when the server does not advertise one.
const defaultChunkSize = 50 * 1024 * 1024

// Put uploads stream into dstDir through the documented Fastt flow:
// POST /api/v1/uploads (init) -> tus POST (create) -> tus PATCH (chunks) ->
// GET /api/v1/uploads/{id} (status). The destination folder id is optional.
func (d *Fastt) Put(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress) (model.Obj, error) {
	if stream == nil {
		return nil, fmt.Errorf("Fastt: file stream is nil")
	}
	name := strings.TrimSpace(stream.GetName())
	if name == "" {
		return nil, fmt.Errorf("Fastt: empty file name")
	}
	if up == nil {
		up = func(float64) {}
	}

	size := stream.GetSize()
	if size < 0 {
		if _, err := stream.CacheFullAndWriter(nil, nil); err != nil {
			return nil, fmt.Errorf("Fastt: failed to cache stream: %w", err)
		}
		size = stream.GetSize()
		if size < 0 {
			return nil, fmt.Errorf("Fastt: failed to determine stream size")
		}
	}

	dstID := ""
	dstPath := "/"
	if dstDir != nil {
		dstID = strings.TrimSpace(dstDir.GetID())
		if dstDir.GetPath() != "" {
			dstPath = dstDir.GetPath()
		}
	}

	initPayload := map[string]any{"name": name, "size": size}
	if dstID != "" {
		id, err := strconv.ParseInt(dstID, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("Fastt: invalid destination folder id %q", dstID)
		}
		initPayload["folder_id"] = id
	}
	var init uploadInitResp
	if err := d.request(ctx, http.MethodPost, "/uploads", nil, initPayload, &init); err != nil {
		return nil, fmt.Errorf("Fastt: failed to start upload: %w", err)
	}
	if strings.TrimSpace(init.Endpoint) == "" || strings.TrimSpace(init.Token) == "" {
		return nil, fmt.Errorf("Fastt: upload init returned incomplete data")
	}

	location, err := d.tusCreate(ctx, init, name, size)
	if err != nil {
		return nil, err
	}
	chunkSize := init.ChunkSize
	if chunkSize <= 0 {
		chunkSize = defaultChunkSize
	}
	if err := d.tusUpload(ctx, location, init.Token, stream, size, chunkSize, up); err != nil {
		return nil, err
	}

	code := strings.TrimSpace(init.Code)
	var st uploadStatusResp
	if err := d.request(ctx, http.MethodGet, "/uploads/"+url.PathEscape(strings.TrimSpace(init.ID)), nil, nil, &st); err != nil {
		return nil, fmt.Errorf("Fastt: failed to check upload: %w", err)
	}
	if st.File != nil && strings.TrimSpace(st.File.Code) != "" {
		code = strings.TrimSpace(st.File.Code)
	}
	if code == "" {
		return nil, fmt.Errorf("Fastt: upload finished but no file code was returned")
	}
	return &model.Object{
		ID:       code,
		Path:     joinObjectPath(dstPath, name),
		Name:     name,
		Size:     size,
		Modified: time.Now(),
		IsFolder: false,
	}, nil
}

// tusCreate opens a tus upload and returns its upload URL.
func (d *Fastt) tusCreate(ctx context.Context, init uploadInitResp, name string, size int64) (string, error) {
	endpoint := strings.TrimSpace(init.Endpoint)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Tus-Resumable", "1.0.0")
	req.Header.Set("Upload-Length", strconv.FormatInt(size, 10))
	req.Header.Set("Upload-Metadata", "filename "+base64.StdEncoding.EncodeToString([]byte(name)))
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(init.Token))
	req.Header.Set("User-Agent", base.UserAgent)
	res, err := base.HttpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("Fastt: tus create failed: %w", err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusCreated && res.StatusCode != http.StatusOK {
		return "", fmt.Errorf("Fastt: tus create failed (HTTP %d): %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	location := strings.TrimSpace(res.Header.Get("Location"))
	if location == "" {
		return "", fmt.Errorf("Fastt: tus create returned no Location")
	}
	return resolveURL(endpoint, location), nil
}

// tusUpload sends the stream in chunks with the tus PATCH method, reporting
// progress through up.
func (d *Fastt) tusUpload(ctx context.Context, uploadURL, token string, stream model.FileStreamer, size, chunkSize int64, up driver.UpdateProgress) error {
	reader := driver.NewLimitedUploadStream(ctx, &driver.ReaderUpdatingProgress{
		Reader:         stream,
		UpdateProgress: up,
	})
	offset := int64(0)
	for offset < size {
		partSize := size - offset
		if partSize > chunkSize {
			partSize = chunkSize
		}
		next, err := d.tusPatch(ctx, uploadURL, token, offset, io.LimitReader(reader, partSize), partSize)
		if err != nil {
			return err
		}
		if next <= offset {
			return fmt.Errorf("Fastt: tus upload offset did not advance")
		}
		offset = next
	}
	return nil
}

// tusPatch sends one chunk and returns the new offset.
func (d *Fastt) tusPatch(ctx context.Context, uploadURL, token string, offset int64, body io.Reader, size int64) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodPatch, uploadURL, body)
	if err != nil {
		return 0, err
	}
	req.ContentLength = size
	req.Header.Set("Tus-Resumable", "1.0.0")
	req.Header.Set("Content-Type", "application/offset+octet-stream")
	req.Header.Set("Upload-Offset", strconv.FormatInt(offset, 10))
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(token))
	req.Header.Set("User-Agent", base.UserAgent)
	res, err := base.HttpClient.Do(req)
	if err != nil {
		return 0, fmt.Errorf("Fastt: tus upload failed: %w", err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	if res.StatusCode != http.StatusNoContent && res.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("Fastt: tus upload failed (HTTP %d): %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	newOffset := offset + size
	if h := strings.TrimSpace(res.Header.Get("Upload-Offset")); h != "" {
		if n, err := strconv.ParseInt(h, 10, 64); err == nil {
			newOffset = n
		}
	}
	return newOffset, nil
}

// resolveURL joins a possibly-relative Location with the endpoint origin.
func resolveURL(endpoint, location string) string {
	if strings.HasPrefix(location, "http://") || strings.HasPrefix(location, "https://") {
		return location
	}
	base, err := url.Parse(endpoint)
	if err != nil {
		return location
	}
	ref, err := url.Parse(location)
	if err != nil {
		return location
	}
	return base.ResolveReference(ref).String()
}
