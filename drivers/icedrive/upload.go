package icedrive

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

const (
	// uploadChunkSize matches the chunk size used by the Icedrive web uploader.
	uploadChunkSize   = 10 * 1024 * 1024
	uploadFilesField  = "files[]"
	uploadAPIVersion  = "x-icedrive-api-version"
	uploadAPIValue    = "2"
	uploadDefaultMime = "application/octet-stream"
)

// uploadEndpoint asks Icedrive for the geo upload ("deposit") endpoints and
// returns the first usable one.
func (d *Icedrive) uploadEndpoint(ctx context.Context) (string, error) {
	var resp GeoFileserverResp
	httpResp, err := d.newRequest().
		SetContext(ctx).
		SetResult(&resp).
		Get(webappAPIBaseURL + "/geo-fileserver-list")
	if err != nil {
		return "", fmt.Errorf("failed to get icedrive upload endpoints: %w", err)
	}
	if err := checkHTTPResponse(httpResp); err != nil {
		return "", err
	}
	if err := resp.Err(); err != nil {
		return "", err
	}
	for _, endpoint := range resp.UploadEndpoints {
		if trimmed := strings.TrimSpace(endpoint); trimmed != "" {
			return trimmed, nil
		}
	}
	return "", fmt.Errorf("icedrive geo-fileserver-list returned no upload endpoints")
}

func (d *Icedrive) Put(ctx context.Context, dstDir model.Obj, file model.FileStreamer, up driver.UpdateProgress) error {
	if dstDir == nil {
		return fmt.Errorf("destination directory is nil")
	}
	if file == nil {
		return fmt.Errorf("file is nil")
	}
	folderID, err := folderNumericID(dstDir.GetID())
	if err != nil {
		return err
	}
	uploadURL, err := d.uploadEndpoint(ctx)
	if err != nil {
		return err
	}

	// The content-range header needs a known size; buffer the stream up-front
	// when the caller cannot provide one.
	if file.GetSize() < 0 {
		if _, err := file.CacheFullAndWriter(nil, nil); err != nil {
			return fmt.Errorf("failed to buffer icedrive upload %q: %w", file.GetName(), err)
		}
	}
	size := file.GetSize()

	moddate := time.Now().Unix()
	if mtime := file.ModTime(); !mtime.IsZero() {
		moddate = mtime.Unix()
	}

	if up == nil {
		up = func(float64) {}
	}
	reader := driver.NewLimitedUploadStream(ctx, &driver.ReaderUpdatingProgress{
		Reader: &driver.SimpleReaderWithSize{
			Reader: file,
			Size:   size,
		},
		UpdateProgress: up,
	})

	mimetype := strings.TrimSpace(file.GetMimetype())
	if mimetype == "" {
		mimetype = uploadDefaultMime
	}

	for offset := int64(0); ; {
		if err := ctx.Err(); err != nil {
			return err
		}

		end := offset + uploadChunkSize
		if end > size {
			end = size
		}
		length := end - offset
		if length < 0 {
			length = 0
		}
		contentEnd := end - 1
		if contentEnd < 0 {
			contentEnd = 0
		}

		// Read the chunk into memory so the multipart part is seekable (safe for
		// resty retries) and its size is known to the multipart builder.
		chunk := make([]byte, int(length))
		if length > 0 {
			if _, err := io.ReadFull(reader, chunk); err != nil {
				return fmt.Errorf("failed to read icedrive upload chunk %d-%d: %w", offset, contentEnd, err)
			}
		}

		var resp UploadChunkResp
		httpResp, err := d.newRequest().
			SetContext(ctx).
			SetHeader(uploadAPIVersion, uploadAPIValue).
			SetHeader("Content-Range", fmt.Sprintf("bytes %d-%d/%d", offset, contentEnd, size)).
			SetMultipartFormData(map[string]string{
				"folderId": folderID,
				"moddate":  strconv.FormatInt(moddate, 10),
			}).
			SetMultipartField(uploadFilesField, file.GetName(), mimetype, bytes.NewReader(chunk)).
			SetResult(&resp).
			Post(uploadURL)
		if err != nil {
			return fmt.Errorf("failed to upload icedrive chunk %d-%d: %w", offset, contentEnd, err)
		}
		if err := checkHTTPResponse(httpResp); err != nil {
			return err
		}
		if err := resp.Err(); err != nil {
			return err
		}

		if end >= size {
			break
		}
		offset = end
	}
	return nil
}
