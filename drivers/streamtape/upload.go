package streamtape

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

// Put uploads stream into dstDir. The flow is: GET /file/ul to mint a
// short-lived upload URL for the target folder, then POST the file as
// multipart/form-data (field "file1") to that URL. The upload server replies
// with the created file's id (linkid), name, size and url.
//
// Live note: uploads of real video content (e.g. video/mp4) are accepted into
// any folder, including the account root and folders created with mkdir.
// Uploads of non-video content are only accepted into the account's designated
// folder (the burner account accepts its "Subtitles" folder); other targets
// answer {"status":500,"msg":"error on our side"}. The provider may remux a
// video on upload, so the stored size/hash can differ from the uploaded bytes.
func (d *Streamtape) Put(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress) (model.Obj, error) {
	if stream == nil {
		return nil, fmt.Errorf("Streamtape: file stream is nil")
	}
	if dstDir == nil {
		return nil, fmt.Errorf("Streamtape: destination dir is nil")
	}
	name := strings.TrimSpace(stream.GetName())
	if name == "" {
		return nil, fmt.Errorf("Streamtape: empty file name")
	}
	if up == nil {
		up = func(float64) {}
	}

	var ul apiResponse[uploadURLResult]
	if err := d.request(ctx, "/file/ul", map[string]string{
		"folder": folderIDOf(dstDir),
	}, &ul); err != nil {
		return nil, fmt.Errorf("Streamtape: failed to get upload url: %w", err)
	}
	if err := ul.err(); err != nil {
		return nil, err
	}
	uploadURL := strings.TrimSpace(ul.Result.URL)
	if uploadURL == "" {
		return nil, fmt.Errorf("Streamtape: upload url is empty")
	}

	result, err := d.uploadFile(ctx, uploadURL, name, stream, up)
	if err != nil {
		return nil, err
	}

	size := stream.GetSize()
	if parsed, perr := strconv.ParseInt(strings.TrimSpace(result.Size), 10, 64); perr == nil {
		size = parsed
	}
	id := strings.TrimSpace(result.ID)
	if id == "" {
		id = linkIDFromURL(result.URL)
	}
	return &model.Object{
		ID:       id,
		Path:     joinObjectPath(dstDir.GetPath(), name),
		Name:     name,
		Size:     size,
		Modified: time.Now(),
		IsFolder: false,
	}, nil
}

// uploadFile POSTs the stream as multipart/form-data (field "file1") to the
// upload URL and returns the parsed upload result.
func (d *Streamtape) uploadFile(ctx context.Context, uploadURL, name string, stream model.FileStreamer, up driver.UpdateProgress) (uploadResult, error) {
	var zero uploadResult
	size := stream.GetSize()
	if size < 0 {
		if _, err := stream.CacheFullAndWriter(nil, nil); err != nil {
			return zero, fmt.Errorf("Streamtape: failed to cache stream: %w", err)
		}
		size = stream.GetSize()
		if size < 0 {
			return zero, fmt.Errorf("Streamtape: failed to determine stream size")
		}
	}

	// Wrap the reader for progress reporting, upload rate limiting and
	// cancellation.
	reader := driver.NewLimitedUploadStream(ctx, &driver.ReaderUpdatingProgress{
		Reader:         stream,
		UpdateProgress: up,
	})

	boundary := "----OpenListStreamtape" + strconv.FormatInt(time.Now().UnixNano(), 16)
	var head bytes.Buffer
	fmt.Fprintf(&head, "--%s\r\n", boundary)
	fmt.Fprintf(&head, "Content-Disposition: form-data; name=\"file1\"; filename=\"%s\"\r\n",
		escapeMultipartFilename(name))
	fmt.Fprintf(&head, "Content-Type: %s\r\n\r\n", utils.GetMimeType(name))
	tail := fmt.Sprintf("\r\n--%s--\r\n", boundary)

	contentLength := int64(head.Len()) + size + int64(len(tail))
	body := io.MultiReader(bytes.NewReader(head.Bytes()), reader, strings.NewReader(tail))

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, uploadURL, body)
	if err != nil {
		return zero, err
	}
	req.ContentLength = contentLength
	req.TransferEncoding = []string{"identity"}
	req.Header.Set("Content-Type", "multipart/form-data; boundary="+boundary)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", DefaultUserAgent)

	res, err := base.HttpClient.Do(req)
	if err != nil {
		return zero, err
	}
	defer res.Body.Close()
	raw, err := io.ReadAll(res.Body)
	if err != nil {
		return zero, err
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return zero, fmt.Errorf("Streamtape: upload status %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}

	var resp apiResponse[uploadResult]
	if err := utils.Json.Unmarshal(raw, &resp); err != nil {
		return zero, fmt.Errorf("Streamtape: failed to decode upload response: %w", err)
	}
	if err := resp.err(); err != nil {
		return zero, err
	}
	return resp.Result, nil
}

// escapeMultipartFilename escapes a file name for a Content-Disposition header.
func escapeMultipartFilename(name string) string {
	name = strings.ReplaceAll(name, "\\", "\\\\")
	name = strings.ReplaceAll(name, "\"", "\\\"")
	name = strings.ReplaceAll(name, "\r", "")
	name = strings.ReplaceAll(name, "\n", "")
	return name
}
