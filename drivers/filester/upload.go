package filester

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

// Put uploads stream into dstDir using the documented Filester upload endpoint
// (multipart field "file" + optional X-Folder-ID header).
func (d *Filester) Put(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress) (model.Obj, error) {
	if stream == nil {
		return nil, fmt.Errorf("Filester: file stream is nil")
	}
	if dstDir == nil {
		return nil, fmt.Errorf("Filester: destination dir is nil")
	}
	name := strings.TrimSpace(stream.GetName())
	if name == "" {
		return nil, fmt.Errorf("Filester: empty file name")
	}
	if up == nil {
		up = func(float64) {}
	}
	dst := d.folderIDOf(dstDir)

	slug, err := d.uploadFile(ctx, dst, name, stream, up)
	if err != nil {
		return nil, err
	}

	return &model.Object{
		ID:       slug,
		Path:     joinObjectPath(dstDir.GetPath(), name),
		Name:     name,
		Size:     stream.GetSize(),
		Modified: time.Now(),
		IsFolder: false,
	}, nil
}

// uploadFile POSTs the stream to /api/v1/upload and returns the created slug.
// The multipart body is assembled with an explicit Content-Length so the upload
// is not sent with chunked transfer encoding.
func (d *Filester) uploadFile(ctx context.Context, folder, name string, stream model.FileStreamer, up driver.UpdateProgress) (string, error) {
	size := stream.GetSize()
	if size < 0 {
		if _, err := stream.CacheFullAndWriter(nil, nil); err != nil {
			return "", fmt.Errorf("Filester: failed to cache stream: %w", err)
		}
		size = stream.GetSize()
		if size < 0 {
			return "", fmt.Errorf("Filester: failed to determine stream size")
		}
	}

	// Wrap the reader for progress reporting, upload rate limiting and
	// cancellation.
	reader := driver.NewLimitedUploadStream(ctx, &driver.ReaderUpdatingProgress{
		Reader:         stream,
		UpdateProgress: up,
	})

	boundary := "----OpenListFilester" + strconv.FormatInt(time.Now().UnixNano(), 16)
	var head bytes.Buffer
	fmt.Fprintf(&head, "--%s\r\n", boundary)
	fmt.Fprintf(&head, "Content-Disposition: form-data; name=\"file\"; filename=\"%s\"\r\n",
		escapeMultipartFilename(name))
	head.WriteString("Content-Type: application/octet-stream\r\n\r\n")
	tail := fmt.Sprintf("\r\n--%s--\r\n", boundary)

	contentLength := int64(head.Len()) + size + int64(len(tail))
	body := io.MultiReader(bytes.NewReader(head.Bytes()), reader, strings.NewReader(tail))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.apiBase()+"/api/v1/upload", body)
	if err != nil {
		return "", err
	}
	req.ContentLength = contentLength
	req.TransferEncoding = []string{"identity"}
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", d.userAgent())
	if key := strings.TrimSpace(d.APIKey); key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if folder != "" && folder != RootFolderID {
		req.Header.Set("X-Folder-ID", folder)
	}

	res, err := base.HttpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return "", err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", fmt.Errorf("Filester: upload status %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}

	var resp uploadResp
	if err := utils.Json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("Filester: failed to decode upload response: %w", err)
	}
	if err := resp.Err(); err != nil {
		return "", err
	}
	slug := strings.TrimSpace(resp.Slug)
	if slug == "" {
		slug = slugFromURL(resp.URL)
	}
	if slug == "" {
		return "", fmt.Errorf("Filester: upload returned no slug")
	}
	return slug, nil
}

// escapeMultipartFilename escapes a file name for a Content-Disposition header.
func escapeMultipartFilename(name string) string {
	name = strings.ReplaceAll(name, "\\", "\\\\")
	name = strings.ReplaceAll(name, "\"", "\\\"")
	name = strings.ReplaceAll(name, "\r", "")
	name = strings.ReplaceAll(name, "\n", "")
	return name
}
