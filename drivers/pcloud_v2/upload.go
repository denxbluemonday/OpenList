package pcloud_v2

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"mime/multipart"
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

// Put uploads a file into dstDir.
//
// pCloud rejects chunked transfer encoding, so the Content-Length must be
// known: unknown length streams are cached first. A zero length file is sent as
// a multipart POST because a zero length PUT does not work.
func (d *PCloudV2) Put(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress) (model.Obj, error) {
	if stream == nil {
		return nil, fmt.Errorf("pcloud: file stream is nil")
	}
	if dstDir == nil {
		return nil, fmt.Errorf("pcloud: destination dir is nil")
	}
	name := strings.TrimSpace(stream.GetName())
	if name == "" {
		return nil, fmt.Errorf("pcloud: empty file name")
	}
	if up == nil {
		up = func(float64) {}
	}
	parentID := numericID(dstDir.GetID())
	if parentID == "" {
		return nil, fmt.Errorf("pcloud: invalid parent folder id %q", dstDir.GetID())
	}

	size := stream.GetSize()
	if size < 0 {
		if _, err := stream.CacheFullAndWriter(nil, nil); err != nil {
			return nil, fmt.Errorf("pcloud: failed to cache stream: %w", err)
		}
		size = stream.GetSize()
		if size < 0 {
			return nil, fmt.Errorf("pcloud: failed to determine stream size")
		}
	}

	// Wrap the reader for progress reporting, rate limiting and cancellation.
	reader := driver.NewLimitedUploadStream(ctx, &driver.ReaderUpdatingProgress{
		Reader:         stream,
		UpdateProgress: up,
	})
	mimetype := strings.TrimSpace(stream.GetMimetype())
	if mimetype == "" {
		mimetype = "application/octet-stream"
	}

	var resp UploadFileResp
	var err error
	if size == 0 {
		err = d.uploadZero(ctx, parentID, name, stream.ModTime(), &resp)
	} else {
		err = d.uploadStream(ctx, parentID, name, stream.ModTime(), size, reader, mimetype, &resp)
	}
	if err != nil {
		return nil, err
	}
	if err := resp.Err(); err != nil {
		return nil, err
	}
	if len(resp.Metadata) != 1 {
		return nil, fmt.Errorf("pcloud: upload returned %d items, expected 1", len(resp.Metadata))
	}
	obj, err := resp.Metadata[0].Object(dstDir.GetPath())
	if err != nil {
		return nil, err
	}
	if len(resp.Checksums) > 0 {
		applyUploadHash(obj, resp.Checksums[0])
	}
	return obj, nil
}

// applyUploadHash attaches the md5/sha1 returned by uploadfile to the object.
func applyUploadHash(obj model.Obj, sum Checksum) {
	hashes := map[*utils.HashType]string{}
	if sum.Md5 != "" {
		hashes[utils.MD5] = sum.Md5
	}
	if sum.Sha1 != "" {
		hashes[utils.SHA1] = sum.Sha1
	}
	if len(hashes) == 0 {
		return
	}
	if o, ok := obj.(*model.Object); ok {
		o.HashInfo = utils.NewHashInfoByMap(hashes)
	}
}

// uploadParams builds the common upload query parameters.
func (d *PCloudV2) uploadParams(parentID, name string, modTime time.Time) map[string]string {
	params := map[string]string{
		"folderid":  parentID,
		"filename":  name,
		"nopartial": "1",
	}
	if strings.TrimSpace(d.AccessToken) != "" {
		params["access_token"] = d.AccessToken
	} else {
		params["auth"] = d.AuthCode
	}
	if !modTime.IsZero() {
		params["mtime"] = strconv.FormatInt(modTime.Unix(), 10)
	}
	return params
}

// uploadStream sends a non-empty file with a PUT and an explicit
// Content-Length (identity encoding).
func (d *PCloudV2) uploadStream(ctx context.Context, parentID, name string, modTime time.Time, size int64, reader io.Reader, mimetype string, out *UploadFileResp) error {
	values := url.Values{}
	for key, value := range d.uploadParams(parentID, name, modTime) {
		values.Set(key, value)
	}
	endpoint := d.apiURL("/uploadfile") + "?" + values.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodPut, endpoint, reader)
	if err != nil {
		return err
	}
	req.ContentLength = size
	req.TransferEncoding = []string{"identity"} // pCloud rejects chunked uploads
	req.Header.Set("Content-Type", mimetype)
	req.Header.Set("Accept", "application/json")
	return d.doUpload(req, out)
}

// uploadZero sends an empty file as a multipart POST (a zero length PUT is
// rejected by pCloud).
func (d *PCloudV2) uploadZero(ctx context.Context, parentID, name string, modTime time.Time, out *UploadFileResp) error {
	var buf bytes.Buffer
	writer := multipart.NewWriter(&buf)
	for key, value := range d.uploadParams(parentID, name, modTime) {
		if err := writer.WriteField(key, value); err != nil {
			return err
		}
	}
	if _, err := writer.CreateFormFile("content", name); err != nil {
		return err
	}
	if err := writer.Close(); err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.apiURL("/uploadfile"), &buf)
	if err != nil {
		return err
	}
	req.ContentLength = int64(buf.Len())
	req.Header.Set("Content-Type", writer.FormDataContentType())
	req.Header.Set("Accept", "application/json")
	return d.doUpload(req, out)
}

// doUpload executes an upload request and decodes the JSON response.
func (d *PCloudV2) doUpload(req *http.Request, out *UploadFileResp) error {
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
		return fmt.Errorf("pcloud: uploadfile status %d: %s", res.StatusCode, strings.TrimSpace(string(raw)))
	}
	if err := utils.Json.Unmarshal(raw, out); err != nil {
		return fmt.Errorf("pcloud: failed to decode upload response: %w", err)
	}
	return nil
}
