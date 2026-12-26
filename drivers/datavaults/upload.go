package datavaults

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

// Put uploads stream into dstDir. It mirrors the documented DataVaults upload
// flow: ask for an upload server + sess_id, POST the file as multipart to that
// server, then move the created file into the destination folder.
func (d *DataVaults) Put(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress) (model.Obj, error) {
	if stream == nil {
		return nil, fmt.Errorf("DataVaults: file stream is nil")
	}
	if dstDir == nil {
		return nil, fmt.Errorf("DataVaults: destination dir is nil")
	}
	name := strings.TrimSpace(stream.GetName())
	if name == "" {
		return nil, fmt.Errorf("DataVaults: empty file name")
	}
	if up == nil {
		up = func(float64) {}
	}
	dstID, err := parseFolderID(dstDir.GetID())
	if err != nil {
		return nil, err
	}

	var srv uploadServerResp
	if err := d.request(ctx, "/upload/server", nil, &srv); err != nil {
		return nil, fmt.Errorf("DataVaults: failed to get upload server: %w", err)
	}
	if err := srv.Err(); err != nil {
		return nil, err
	}
	serverURL := strings.TrimSpace(srv.Result)
	sessID := strings.TrimSpace(srv.SessID)
	if serverURL == "" || sessID == "" {
		return nil, fmt.Errorf("DataVaults: upload/server returned incomplete data")
	}

	code, err := d.uploadFile(ctx, serverURL, sessID, name, stream, up)
	if err != nil {
		return nil, err
	}

	// The upload server places the file in the account root; move it into the
	// requested destination folder (a root target is already satisfied).
	if err := d.moveFileToFolder(ctx, code, dstID); err != nil {
		return nil, fmt.Errorf("DataVaults: uploaded %s but failed to move it to folder %d: %w", code, dstID, err)
	}

	d.invalidateSizeCache()
	return &model.Object{
		ID:       fileObjectID(code),
		Path:     joinObjectPath(dstDir.GetPath(), name),
		Name:     name,
		Size:     stream.GetSize(),
		Modified: time.Now(),
		IsFolder: false,
	}, nil
}

// uploadFile POSTs the stream to the DataVaults upload server and returns the
// created file_code. The multipart body is assembled with an explicit
// Content-Length so the upload is not sent with chunked transfer encoding.
func (d *DataVaults) uploadFile(ctx context.Context, serverURL, sessID, name string, stream model.FileStreamer, up driver.UpdateProgress) (string, error) {
	size := stream.GetSize()
	if size < 0 {
		if _, err := stream.CacheFullAndWriter(nil, nil); err != nil {
			return "", fmt.Errorf("DataVaults: failed to cache stream: %w", err)
		}
		size = stream.GetSize()
		if size < 0 {
			return "", fmt.Errorf("DataVaults: failed to determine stream size")
		}
	}

	// Wrap the reader for progress reporting, upload rate limiting and
	// cancellation.
	reader := driver.NewLimitedUploadStream(ctx, &driver.ReaderUpdatingProgress{
		Reader:         stream,
		UpdateProgress: up,
	})

	boundary := "----OpenListDataVaults" + strconv.FormatInt(time.Now().UnixNano(), 16)
	var head bytes.Buffer
	writeField := func(field, value string) {
		fmt.Fprintf(&head, "--%s\r\n", boundary)
		fmt.Fprintf(&head, "Content-Disposition: form-data; name=\"%s\"\r\n\r\n", field)
		head.WriteString(value)
		head.WriteString("\r\n")
	}
	writeField("sess_id", sessID)
	writeField("utype", "prem")
	fmt.Fprintf(&head, "--%s\r\n", boundary)
	fmt.Fprintf(&head, "Content-Disposition: form-data; name=\"file_0\"; filename=\"%s\"\r\n",
		escapeMultipartFilename(name))
	head.WriteString("Content-Type: application/octet-stream\r\n\r\n")
	tail := fmt.Sprintf("\r\n--%s--\r\n", boundary)

	contentLength := int64(head.Len()) + size + int64(len(tail))
	body := io.MultiReader(bytes.NewReader(head.Bytes()), reader, strings.NewReader(tail))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, serverURL, body)
	if err != nil {
		return "", err
	}
	req.ContentLength = contentLength
	req.TransferEncoding = []string{"identity"}
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", d.userAgent())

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
		return "", fmt.Errorf("DataVaults: upload status %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}

	var results []uploadResult
	if err := utils.Json.Unmarshal(raw, &results); err != nil {
		return "", fmt.Errorf("DataVaults: failed to decode upload response: %w", err)
	}
	if len(results) == 0 {
		return "", fmt.Errorf("DataVaults: upload returned no result: %s", strings.TrimSpace(string(raw)))
	}
	if status := strings.TrimSpace(results[0].FileStatus); status != "" && !strings.EqualFold(status, "OK") {
		return "", fmt.Errorf("DataVaults: upload failed with status %q", status)
	}
	code := strings.TrimSpace(results[0].FileCode)
	if code == "" {
		return "", fmt.Errorf("DataVaults: upload returned no file_code")
	}
	return code, nil
}

// escapeMultipartFilename escapes a file name for a Content-Disposition header.
func escapeMultipartFilename(name string) string {
	name = strings.ReplaceAll(name, "\\", "\\\\")
	name = strings.ReplaceAll(name, "\"", "\\\"")
	name = strings.ReplaceAll(name, "\r", "")
	name = strings.ReplaceAll(name, "\n", "")
	return name
}
