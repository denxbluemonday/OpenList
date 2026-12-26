package box

import (
	"bytes"
	"context"
	"crypto/sha1"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/textproto"
	"net/url"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	log "github.com/sirupsen/logrus"
)

const (
	uploadBaseURL = "https://upload.box.com/api/2.0"

	// Box requires a single request upload to stay at or below 50 MiB, larger
	// files must be uploaded with an upload session.
	minUploadCutoff     int64 = 50 * 1024 * 1024
	defaultUploadCutoff int64 = 50 * 1024 * 1024
	// defaultPartSize is only used when a session does not report a part size.
	defaultPartSize int64 = 8 * 1024 * 1024

	commitMaxRetries = 5
	commitRetryDelay = 2 * time.Second
	abortTimeout     = 30 * time.Second
)

// apiError is a parsed Box API error which keeps the machine readable code.
type apiError struct {
	Status  int
	Code    string
	Message string
}

func (e *apiError) Error() string {
	switch {
	case e.Message != "":
		return fmt.Sprintf("box: %s", e.Message)
	case e.Code != "":
		return fmt.Sprintf("box: %s", e.Code)
	default:
		return fmt.Sprintf("box: unexpected status %d", e.Status)
	}
}

// boxErrorFromBody converts a Box error response body into an error.
func boxErrorFromBody(status int, body []byte) error {
	var payload ErrorResponse
	if err := utils.Json.Unmarshal(body, &payload); err == nil && (payload.Code != "" || payload.Message != "") {
		if payload.Status == 0 {
			payload.Status = status
		}
		return &apiError{Status: payload.Status, Code: payload.Code, Message: payload.Message}
	}
	return fmt.Errorf("box: unexpected status %d: %s", status, strings.TrimSpace(string(body)))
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

// sha1Digest produces a digest using sha1 as per RFC3230.
func sha1Digest(sum []byte) string {
	return "sha=" + base64.StdEncoding.EncodeToString(sum)
}

// uploadPartCount returns the number of parts needed to upload size bytes.
func uploadPartCount(size, partSize int64) int {
	if size <= 0 || partSize <= 0 {
		return 0
	}
	return int((size + partSize - 1) / partSize)
}

// newUploadAttributes builds the "attributes" JSON object of an upload.
func newUploadAttributes(name, parentID string, modTime time.Time) UploadAttributes {
	attributes := UploadAttributes{Name: name, Parent: &Parent{ID: parentID}}
	if !modTime.IsZero() {
		t := modTime.UTC().Format(time.RFC3339)
		attributes.ContentCreatedAt = t
		attributes.ContentModifiedAt = t
	}
	return attributes
}

// buildUploadMultipart builds the multipart envelope of a simple upload.
//
// It returns the bytes written before the file content, the closing boundary
// and the exact overall Content-Length so that the request can be streamed
// without buffering the whole file in memory.
func buildUploadMultipart(attributes []byte, fileName string, fileSize int64) (head, trailer []byte, contentLength int64, contentType string, err error) {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)

	header := textproto.MIMEHeader{}
	header.Set("Content-Disposition", `form-data; name="attributes"`)
	header.Set("Content-Type", "application/json")
	part, err := writer.CreatePart(header)
	if err != nil {
		return nil, nil, 0, "", err
	}
	if _, err = part.Write(attributes); err != nil {
		return nil, nil, 0, "", err
	}
	// CreateFormFile writes the file part header and escapes the file name, but
	// does not write any content, so buf ends right before the file bytes.
	if _, err = writer.CreateFormFile("contents", fileName); err != nil {
		return nil, nil, 0, "", err
	}

	boundary := writer.Boundary()
	head = append([]byte(nil), buf.Bytes()...)
	trailer = []byte("\r\n--" + boundary + "--\r\n")
	contentLength = int64(len(head)) + fileSize + int64(len(trailer))
	return head, trailer, contentLength, "multipart/form-data; boundary=" + boundary, nil
}

// doUploadJSON performs a small JSON request against the upload API. The
// payload is buffered so the request can safely be retried once after a token
// refresh.
func (d *Box) doUploadJSON(ctx context.Context, method, endpoint string, payload []byte, headers map[string]string, out any) error {
	for attempt := 0; ; attempt++ {
		var body io.Reader
		if payload != nil {
			body = bytes.NewReader(payload)
		}
		req, err := http.NewRequestWithContext(ctx, method, endpoint, body)
		if err != nil {
			return err
		}
		if payload != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		req.Header.Set("Authorization", "Bearer "+d.AccessToken)

		res, err := base.HttpClient.Do(req)
		if err != nil {
			return err
		}
		raw, readErr := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if readErr != nil {
			return readErr
		}
		if res.StatusCode == http.StatusUnauthorized && attempt == 0 {
			if err := d.refreshToken(); err != nil {
				return err
			}
			continue
		}
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			return boxErrorFromBody(res.StatusCode, raw)
		}
		if out != nil {
			if err := utils.Json.Unmarshal(raw, out); err != nil {
				return fmt.Errorf("box: failed to decode response: %w", err)
			}
		}
		return nil
	}
}

// createUploadSession creates a chunked upload session for a new file or a new
// version of an existing file.
func (d *Box) createUploadSession(ctx context.Context, dstDir model.Obj, name string, size int64, versionID string) (*UploadSessionResponse, error) {
	request := UploadSessionRequest{FileSize: size}
	endpoint := uploadBaseURL + "/files/upload_sessions"
	if versionID != "" {
		endpoint = uploadBaseURL + "/files/" + url.PathEscape(versionID) + "/upload_sessions"
	} else {
		request.FolderID = dstDir.GetID()
		request.FileName = name
	}
	payload, err := utils.Json.Marshal(request)
	if err != nil {
		return nil, err
	}
	var session UploadSessionResponse
	if err := d.doUploadJSON(ctx, http.MethodPost, endpoint, payload, nil, &session); err != nil {
		return nil, fmt.Errorf("box: failed to create upload session: %w", err)
	}
	if strings.TrimSpace(session.ID) == "" {
		return nil, fmt.Errorf("box: upload session returned an empty id")
	}
	return &session, nil
}

// uploadPart uploads a single chunk of an upload session.
func (d *Box) uploadPart(ctx context.Context, sessionID string, offset, total int64, chunk []byte) (*Part, error) {
	sum := sha1.Sum(chunk)
	endpoint := uploadBaseURL + "/files/upload_sessions/" + url.PathEscape(sessionID)
	headers := map[string]string{
		"Content-Type":  "application/octet-stream",
		"Content-Range": fmt.Sprintf("bytes %d-%d/%d", offset, offset+int64(len(chunk))-1, total),
		"Digest":        sha1Digest(sum[:]),
	}
	for attempt := 0; ; attempt++ {
		req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, bytes.NewReader(chunk))
		if err != nil {
			return nil, err
		}
		req.ContentLength = int64(len(chunk))
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		req.Header.Set("Authorization", "Bearer "+d.AccessToken)

		res, err := base.HttpClient.Do(req)
		if err != nil {
			return nil, err
		}
		raw, readErr := io.ReadAll(res.Body)
		_ = res.Body.Close()
		if readErr != nil {
			return nil, readErr
		}
		if res.StatusCode == http.StatusUnauthorized && attempt == 0 {
			if err := d.refreshToken(); err != nil {
				return nil, err
			}
			continue
		}
		if res.StatusCode < 200 || res.StatusCode >= 300 {
			return nil, boxErrorFromBody(res.StatusCode, raw)
		}
		var response UploadPartResponse
		if err := utils.Json.Unmarshal(raw, &response); err != nil {
			return nil, fmt.Errorf("box: failed to decode upload part response: %w", err)
		}
		return &response.Part, nil
	}
}

// abortUpload cancels an upload session, best effort.
func (d *Box) abortUpload(sessionID string) {
	ctx, cancel := context.WithTimeout(context.Background(), abortTimeout)
	defer cancel()
	endpoint := uploadBaseURL + "/files/upload_sessions/" + url.PathEscape(sessionID)
	if err := d.doUploadJSON(ctx, http.MethodDelete, endpoint, nil, nil, nil); err != nil {
		log.Warnf("box: failed to abort upload session %s: %v", sessionID, err)
	}
}

// commitUpload finalises an upload session. Box occasionally reports a
// transient parts_mismatch right after the parts have been uploaded, so the
// commit is retried a few times.
func (d *Box) commitUpload(ctx context.Context, sessionID string, parts []Part, digest []byte, modTime time.Time) (*BoxItem, error) {
	attributes := CommitUploadAttributes{}
	if !modTime.IsZero() {
		t := modTime.UTC().Format(time.RFC3339)
		attributes.ContentCreatedAt = t
		attributes.ContentModifiedAt = t
	}
	payload, err := utils.Json.Marshal(CommitUpload{Parts: parts, Attributes: attributes})
	if err != nil {
		return nil, err
	}
	endpoint := uploadBaseURL + "/files/upload_sessions/" + url.PathEscape(sessionID) + "/commit"
	headers := map[string]string{"Digest": sha1Digest(digest)}

	var lastErr error
	for attempt := 0; attempt < commitMaxRetries; attempt++ {
		if attempt > 0 {
			select {
			case <-ctx.Done():
				return nil, ctx.Err()
			case <-time.After(commitRetryDelay):
			}
		}
		var result BoxFolderItemsResponse
		if err := d.doUploadJSON(ctx, http.MethodPost, endpoint, payload, headers, &result); err != nil {
			lastErr = err
			var apiErr *apiError
			if errors.As(err, &apiErr) && apiErr.Code == "parts_mismatch" {
				continue
			}
			return nil, fmt.Errorf("box: failed to commit upload: %w", err)
		}
		if len(result.Entries) != 1 {
			return nil, fmt.Errorf("box: commit returned %d entries, expected 1", len(result.Entries))
		}
		return &result.Entries[0], nil
	}
	return nil, fmt.Errorf("box: failed to commit upload after %d attempts: %w", commitMaxRetries, lastErr)
}

// uploadSimple uploads a file in a single multipart request.
func (d *Box) uploadSimple(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress, versionID string, size int64) (model.Obj, error) {
	attributes, err := utils.Json.Marshal(newUploadAttributes(stream.GetName(), dstDir.GetID(), stream.ModTime()))
	if err != nil {
		return nil, err
	}
	head, trailer, contentLength, contentType, err := buildUploadMultipart(attributes, stream.GetName(), size)
	if err != nil {
		return nil, err
	}
	counted := &countingReader{r: driver.NewLimitedUploadStream(ctx, &driver.ReaderUpdatingProgress{
		Reader:         stream,
		UpdateProgress: up,
	})}
	body := io.MultiReader(bytes.NewReader(head), io.LimitReader(counted, size), bytes.NewReader(trailer))

	endpoint := uploadBaseURL + "/files/content"
	if versionID != "" {
		endpoint = uploadBaseURL + "/files/" + url.PathEscape(versionID) + "/content"
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, body)
	if err != nil {
		return nil, err
	}
	req.ContentLength = contentLength
	req.Header.Set("Content-Type", contentType)
	req.Header.Set("Authorization", "Bearer "+d.AccessToken)

	res, err := base.HttpClient.Do(req)
	if err != nil {
		return nil, err
	}
	raw, readErr := io.ReadAll(res.Body)
	_ = res.Body.Close()
	if readErr != nil {
		return nil, readErr
	}
	if res.StatusCode == http.StatusUnauthorized {
		if err := d.refreshToken(); err != nil {
			return nil, err
		}
		return nil, fmt.Errorf("box: upload unauthorized, token refreshed, please retry")
	}
	if res.StatusCode < 200 || res.StatusCode >= 300 {
		return nil, boxErrorFromBody(res.StatusCode, raw)
	}
	if counted.n != size {
		return nil, fmt.Errorf("box: upload stream truncated: expected %d bytes, read %d", size, counted.n)
	}
	var result BoxFolderItemsResponse
	if err := utils.Json.Unmarshal(raw, &result); err != nil {
		return nil, fmt.Errorf("box: failed to decode upload response: %w", err)
	}
	if len(result.Entries) != 1 {
		return nil, fmt.Errorf("box: upload returned %d entries, expected 1", len(result.Entries))
	}
	return boxItemToObj(result.Entries[0], dstDir.GetPath()), nil
}

// uploadChunked uploads a file using an upload session.
func (d *Box) uploadChunked(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress, versionID string, size int64) (model.Obj, error) {
	session, err := d.createUploadSession(ctx, dstDir, stream.GetName(), size, versionID)
	if err != nil {
		return nil, err
	}
	partSize := session.PartSize
	if partSize <= 0 {
		partSize = defaultPartSize
	}
	partCount := session.TotalParts
	if partCount <= 0 {
		partCount = uploadPartCount(size, partSize)
	}

	committed := false
	defer func() {
		if !committed {
			d.abortUpload(session.ID)
		}
	}()

	parts := make([]Part, 0, partCount)
	hasher := sha1.New()
	buffer := make([]byte, partSize)
	offset := int64(0)
	for part := 0; part < partCount; part++ {
		if utils.IsCanceled(ctx) {
			return nil, ctx.Err()
		}
		chunkSize := partSize
		if remaining := size - offset; remaining < chunkSize {
			chunkSize = remaining
		}
		chunk := buffer[:chunkSize]
		if _, err := io.ReadFull(stream, chunk); err != nil {
			return nil, fmt.Errorf("box: failed to read upload chunk: %w", err)
		}
		hasher.Write(chunk)
		uploaded, err := d.uploadPart(ctx, session.ID, offset, size, chunk)
		if err != nil {
			return nil, fmt.Errorf("box: failed to upload part %d/%d: %w", part+1, partCount, err)
		}
		parts = append(parts, *uploaded)
		offset += chunkSize
		up(float64(offset) / float64(size) * 100)
	}

	item, err := d.commitUpload(ctx, session.ID, parts, hasher.Sum(nil), stream.ModTime())
	if err != nil {
		return nil, err
	}
	committed = true
	return boxItemToObj(*item, dstDir.GetPath()), nil
}
