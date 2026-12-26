package filekeeper

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
)

// apiBase returns the configured API base URL without a trailing slash.
func (d *FileKeeper) apiBase() string {
	base := strings.TrimRight(strings.TrimSpace(d.APIBase), "/")
	if base == "" {
		base = DefaultAPIBase
	}
	return base
}

func (d *FileKeeper) userAgent() string {
	if ua := strings.TrimSpace(d.UserAgent); ua != "" {
		return ua
	}
	return DefaultUserAgent
}

// request performs an authenticated GET request against the FileKeeper API. The
// API key is always sent as the "key" query parameter, and the decoded JSON is
// stored into result when it is not nil.
func (d *FileKeeper) request(ctx context.Context, endpoint string, params map[string]string, result any) error {
	req := base.RestyClient.R().
		SetContext(ctx).
		SetHeader("Accept", "application/json").
		SetHeader("User-Agent", d.userAgent()).
		SetQueryParam("key", d.APIKey)
	for k, v := range params {
		req.SetQueryParam(k, v)
	}
	if result != nil {
		req.SetResult(result)
	}
	res, err := req.Get(d.apiBase() + endpoint)
	if err != nil {
		return err
	}
	if res.IsError() {
		return fmt.Errorf("FileKeeper: unexpected status %d: %s", res.StatusCode(), strings.TrimSpace(res.String()))
	}
	return nil
}

// rootFolderID returns the numeric folder id configured as the storage root.
func (d *FileKeeper) rootFolderID() (int64, error) {
	raw := strings.TrimSpace(d.RootFolderID)
	if raw == "" {
		raw = "0"
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("FileKeeper: invalid root_folder_id %q", d.RootFolderID)
	}
	return id, nil
}

// fetchFileSizes builds a file_code -> size map from the flat /file/list
// endpoint, which is the only listing that reports sizes. The result is cached
// briefly to avoid re-reading the whole account on every directory listing.
func (d *FileKeeper) fetchFileSizes(ctx context.Context) (map[string]int64, error) {
	sizes := make(map[string]int64)
	const perPage = 200
	for page := 1; ; page++ {
		var resp fileListResp
		err := d.request(ctx, "/file/list", map[string]string{
			"page":     strconv.Itoa(page),
			"per_page": strconv.Itoa(perPage),
		}, &resp)
		if err != nil {
			return nil, err
		}
		if err := resp.Err(); err != nil {
			return nil, err
		}
		for _, f := range resp.Result.Files {
			if code := strings.TrimSpace(f.FileCode); code != "" {
				sizes[code] = f.Size
			}
		}
		if len(resp.Result.Files) < perPage {
			break
		}
		if resp.Result.ResultsTotal > 0 && page*perPage >= resp.Result.ResultsTotal {
			break
		}
		if page >= 1000 { // safety valve
			break
		}
	}
	return sizes, nil
}

// cachedFileSizes returns the cached size map, refreshing it when the TTL has
// expired. A nil map is returned when the refresh fails.
func (d *FileKeeper) cachedFileSizes(ctx context.Context) map[string]int64 {
	d.sizeMu.Lock()
	if d.sizeMap != nil && time.Since(d.sizeAt) < sizeCacheTTL {
		cached := d.sizeMap
		d.sizeMu.Unlock()
		return cached
	}
	d.sizeMu.Unlock()

	sizes, err := d.fetchFileSizes(ctx)
	if err != nil {
		return nil
	}
	d.sizeMu.Lock()
	d.sizeMap = sizes
	d.sizeAt = time.Now()
	d.sizeMu.Unlock()
	return sizes
}

// invalidateSizeCache drops the cached size map (used after write operations).
func (d *FileKeeper) invalidateSizeCache() {
	d.sizeMu.Lock()
	d.sizeMap = nil
	d.sizeAt = time.Time{}
	d.sizeMu.Unlock()
}

const sizeCacheTTL = 60 * time.Second

// folderObjectID and fileObjectID build the opaque object IDs used internally.
// Folder ids and file codes come from different namespaces, so they are tagged
// to stay unambiguous.
func folderObjectID(fldID int64) string {
	return "folder:" + strconv.FormatInt(fldID, 10)
}

func fileObjectID(fileCode string) string {
	return "file:" + fileCode
}

// parseFolderID extracts the numeric folder id from an object ID, tolerating a
// bare number as well as the "folder:<id>" form.
func parseFolderID(id string) (int64, error) {
	raw := strings.TrimSpace(id)
	if raw == "" {
		return 0, fmt.Errorf("FileKeeper: empty folder id")
	}
	if strings.HasPrefix(raw, "file:") {
		return 0, fmt.Errorf("FileKeeper: %q is a file id, not a folder id", id)
	}
	raw = strings.TrimPrefix(raw, "folder:")
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		return 0, fmt.Errorf("FileKeeper: invalid folder id %q", id)
	}
	return n, nil
}

// fileCodeOf extracts the file_code from an object ID.
func fileCodeOf(id string) string {
	return strings.TrimPrefix(strings.TrimSpace(id), "file:")
}

// moveFileToFolder calls file/set_folder to place a file into a folder. The
// FileKeeper API rejects fld_id=0 ("No such folder") and cannot move a file back
// to the account root; new files (upload) already live in the root by default,
// so a root target is a no-op.
func (d *FileKeeper) moveFileToFolder(ctx context.Context, code string, dstID int64) error {
	if dstID == 0 {
		return nil
	}
	var resp statusMsg
	if err := d.request(ctx, "/file/set_folder", map[string]string{
		"file_code": code,
		"fld_id":    strconv.FormatInt(dstID, 10),
	}, &resp); err != nil {
		return err
	}
	return resp.Err()
}

// joinObjectPath appends a child name to a parent path.
func joinObjectPath(parent, name string) string {
	if parent == "" || parent == "/" {
		return "/" + name
	}
	return strings.TrimSuffix(parent, "/") + "/" + name
}

// parseFileKeeperTime parses the "YYYY-MM-DD HH:MM:SS" timestamps used by the
// API. An unparsable value yields the zero time.
func parseFileKeeperTime(value string) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	t, err := time.Parse("2006-01-02 15:04:05", value)
	if err != nil {
		return time.Time{}
	}
	return t
}
