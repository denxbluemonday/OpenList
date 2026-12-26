package iceyfile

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

// Put uploads stream into dstDir through POST /file/upload (a single multipart
// request; the provider API has no chunked upload). The destination folder id
// is omitted for the account root.
func (d *IceyFile) Put(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress) (model.Obj, error) {
	if stream == nil {
		return nil, fmt.Errorf("IceyFile: file stream is nil")
	}
	name := strings.TrimSpace(stream.GetName())
	if name == "" {
		return nil, fmt.Errorf("IceyFile: empty file name")
	}
	if up == nil {
		up = func(float64) {}
	}

	size := stream.GetSize()
	if size < 0 {
		if _, err := stream.CacheFullAndWriter(nil, nil); err != nil {
			return nil, fmt.Errorf("IceyFile: failed to cache stream: %w", err)
		}
		size = stream.GetSize()
		if size < 0 {
			return nil, fmt.Errorf("IceyFile: failed to determine stream size")
		}
	}

	if err := d.ensureLogin(ctx); err != nil {
		return nil, err
	}
	d.loginMu.Lock()
	token, account := d.accessToken, d.accountID
	d.loginMu.Unlock()

	dstID := ""
	dstPath := "/"
	if dstDir != nil {
		dstID = strings.TrimSpace(dstDir.GetID())
		if dstDir.GetPath() != "" {
			dstPath = dstDir.GetPath()
		}
	}

	mime := strings.TrimSpace(stream.GetMimetype())
	if mime == "" {
		mime = "application/octet-stream"
	}

	fileID, err := d.uploadFile(ctx, token, account, dstID, name, mime, size, stream, up)
	if err != nil {
		return nil, err
	}
	return &model.Object{
		ID:       fileID,
		Path:     joinObjectPath(dstPath, name),
		Name:     name,
		Size:     size,
		Modified: time.Now(),
		IsFolder: false,
	}, nil
}

// uploadFile POSTs the stream as multipart/form-data with an explicit
// Content-Length so the request is not sent chunked. It returns the new file id.
func (d *IceyFile) uploadFile(ctx context.Context, token, account, folderID, name, mime string,
	size int64, stream model.FileStreamer, up driver.UpdateProgress) (string, error) {

	reader := driver.NewLimitedUploadStream(ctx, &driver.ReaderUpdatingProgress{
		Reader:         stream,
		UpdateProgress: up,
	})

	boundary := "----OpenListIceyFile" + strconv.FormatInt(time.Now().UnixNano(), 16)
	var head bytes.Buffer
	writeField := func(k, v string) {
		fmt.Fprintf(&head, "--%s\r\n", boundary)
		fmt.Fprintf(&head, "Content-Disposition: form-data; name=\"%s\"\r\n\r\n", k)
		head.WriteString(v)
		head.WriteString("\r\n")
	}
	writeField("access_token", token)
	writeField("account_id", account)
	if folderID != "" {
		writeField("folder_id", folderID)
	}
	fmt.Fprintf(&head, "--%s\r\n", boundary)
	fmt.Fprintf(&head, "Content-Disposition: form-data; name=\"upload_file\"; filename=\"%s\"\r\n",
		escapeMultipartFilename(name))
	fmt.Fprintf(&head, "Content-Type: %s\r\n\r\n", mime)
	tail := fmt.Sprintf("\r\n--%s--\r\n", boundary)

	contentLength := int64(head.Len()) + size + int64(len(tail))
	body := io.MultiReader(bytes.NewReader(head.Bytes()), reader, strings.NewReader(tail))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, DefaultAPIBase+"/file/upload", body)
	if err != nil {
		return "", err
	}
	req.ContentLength = contentLength
	req.TransferEncoding = []string{"identity"}
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", base.UserAgent)

	res, err := base.HttpClient.Do(req)
	if err != nil {
		return "", fmt.Errorf("IceyFile: failed to upload: %w", err)
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return "", err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return "", fmt.Errorf("IceyFile: upload failed (HTTP %d): %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}

	var resp uploadResp
	if err := utils.Json.Unmarshal(raw, &resp); err != nil {
		return "", fmt.Errorf("IceyFile: failed to decode upload response: %w", err)
	}
	if err := resp.Err(); err != nil {
		return "", err
	}
	if len(resp.Data) == 0 {
		return "", fmt.Errorf("IceyFile: upload returned no file")
	}
	file := resp.Data[0]
	if msg := strings.TrimSpace(file.Error); msg != "" {
		return "", fmt.Errorf("IceyFile: upload error: %s", msg)
	}
	id := strings.TrimSpace(file.FileID)
	if id == "" {
		return "", fmt.Errorf("IceyFile: upload returned no file id")
	}
	return id, nil
}

// escapeMultipartFilename escapes a file name for a Content-Disposition header.
func escapeMultipartFilename(name string) string {
	name = strings.ReplaceAll(name, "\\", "\\\\")
	name = strings.ReplaceAll(name, "\"", "\\\"")
	name = strings.ReplaceAll(name, "\r", "")
	name = strings.ReplaceAll(name, "\n", "")
	return name
}
