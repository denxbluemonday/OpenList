package patrins

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

// Put uploads stream into dstDir using the documented direct-upload flow:
// POST /api/upload-direct/init -> PUT the raw bytes to the returned uploadUrl ->
// POST /api/upload-finalize.
func (d *Patrins) Put(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress) (model.Obj, error) {
	if stream == nil {
		return nil, fmt.Errorf("Patrins: file stream is nil")
	}
	if dstDir == nil {
		return nil, fmt.Errorf("Patrins: destination dir is nil")
	}
	name := strings.TrimSpace(stream.GetName())
	if name == "" {
		return nil, fmt.Errorf("Patrins: empty file name")
	}
	if up == nil {
		up = func(float64) {}
	}

	size := stream.GetSize()
	if size < 0 {
		if _, err := stream.CacheFullAndWriter(nil, nil); err != nil {
			return nil, fmt.Errorf("Patrins: failed to cache stream: %w", err)
		}
		size = stream.GetSize()
		if size < 0 {
			return nil, fmt.Errorf("Patrins: failed to determine stream size")
		}
	}

	folderID, err := parseFolderID(dstDir)
	if err != nil {
		return nil, err
	}
	mimeType := strings.TrimSpace(stream.GetMimetype())
	if mimeType == "" {
		mimeType = "application/octet-stream"
	}

	// Step 1 - initialize the upload session.
	initBody := map[string]any{
		"fileName": name,
		"fileSize": size,
		"mimeType": mimeType,
	}
	if folderID != "" {
		initBody["folderId"] = folderID
	}
	var init uploadInitResp
	if err := d.request(ctx, http.MethodPost, "/api/upload-direct/init", nil, nil, initBody, &init); err != nil {
		return nil, fmt.Errorf("Patrins: failed to init upload: %w", err)
	}
	if strings.TrimSpace(init.UploadID) == "" || strings.TrimSpace(init.UploadURL) == "" {
		return nil, fmt.Errorf("Patrins: upload init returned incomplete data")
	}

	// Step 2 - stream the raw bytes.
	if err := d.uploadBytes(ctx, init.UploadURL, size, stream, up); err != nil {
		return nil, err
	}

	// Step 3 - finalize and persist the file.
	var fin uploadFinalizeResp
	if err := d.request(ctx, http.MethodPost, "/api/upload-finalize", nil, nil,
		map[string]any{"uploadId": init.UploadID}, &fin); err != nil {
		return nil, fmt.Errorf("Patrins: failed to finalize upload: %w", err)
	}
	if !fin.Success {
		return nil, fmt.Errorf("Patrins: upload finalize failed: %s", strings.TrimSpace(fin.Error))
	}

	id := strings.TrimSpace(fin.File.ID)
	if id == "" {
		return nil, fmt.Errorf("Patrins: upload finalize returned no file id")
	}
	return &model.Object{
		ID:       fileObjectID(id),
		Path:     joinObjectPath(dstDir.GetPath(), name),
		Name:     name,
		Size:     fin.File.Size,
		IsFolder: false,
		Modified: time.Now(),
	}, nil
}

// uploadBytes PUTs the stream to uploadUrl (a path relative to the API base) as a
// raw application/octet-stream body with an explicit Content-Length so the bytes
// are not sent chunked.
func (d *Patrins) uploadBytes(ctx context.Context, uploadURL string, size int64, stream model.FileStreamer, up driver.UpdateProgress) error {
	reader := driver.NewLimitedUploadStream(ctx, &driver.ReaderUpdatingProgress{
		Reader:         stream,
		UpdateProgress: up,
	})

	target := uploadURL
	if !strings.HasPrefix(target, "http://") && !strings.HasPrefix(target, "https://") {
		target = d.apiBase() + "/" + strings.TrimPrefix(uploadURL, "/")
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPut, target, reader)
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.TransferEncoding = []string{"identity"}
	req.Header.Set("Content-Type", "application/octet-stream")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+d.bearerToken())

	res, err := base.HttpClient.Do(req)
	if err != nil {
		return err
	}
	defer res.Body.Close()

	if res.StatusCode < 200 || res.StatusCode >= 300 {
		raw, _ := io.ReadAll(res.Body)
		return fmt.Errorf("Patrins: upload failed with status %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	// Drain the body so the connection can be reused.
	_, _ = io.Copy(io.Discard, res.Body)
	return nil
}
