package pcloud_v2

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

type APIError struct {
	Result int    `json:"result"`
	Error  string `json:"error"`
}

func (e APIError) Err() error {
	if e.Result == 0 {
		return nil
	}
	if e.Error != "" {
		return fmt.Errorf("pCloud error %d: %s", e.Result, e.Error)
	}
	return fmt.Errorf("pCloud error: result code %d", e.Result)
}

type APIServerResp struct {
	Result int      `json:"result"`
	Error  string   `json:"error"`
	API    []string `json:"api"`
}

func (r APIServerResp) Err() error {
	return APIError{Result: r.Result, Error: r.Error}.Err()
}

// UserInfoResp is the minimal shape of GET /userinfo, used to validate the
// credentials during Init.
type UserInfoResp struct {
	Result int    `json:"result"`
	Error  string `json:"error"`
}

func (r UserInfoResp) Err() error {
	return APIError{Result: r.Result, Error: r.Error}.Err()
}

// ItemResp is the response of the folder/file operations that return a single
// metadata object (createfolder, renamefile, renamefolder, copyfile, ...).
type ItemResp struct {
	Result   int         `json:"result"`
	Error    string      `json:"error"`
	Metadata *FileObject `json:"metadata,omitempty"`
}

func (r ItemResp) Err() error {
	return APIError{Result: r.Result, Error: r.Error}.Err()
}

// Checksum is an entry of the "checksums" array returned by uploadfile.
type Checksum struct {
	Sha1 string `json:"sha1,omitempty"`
	Md5  string `json:"md5,omitempty"`
}

// UploadFileResp is the response of the /uploadfile endpoint.
type UploadFileResp struct {
	Result    int          `json:"result"`
	Error     string       `json:"error"`
	Metadata  []FileObject `json:"metadata,omitempty"`
	Checksums []Checksum   `json:"checksums,omitempty"`
}

func (r UploadFileResp) Err() error {
	return APIError{Result: r.Result, Error: r.Error}.Err()
}

type ListFolderResp struct {
	Result   int         `json:"result"`
	Error    string      `json:"error"`
	Metadata *FolderMeta `json:"metadata,omitempty"`
}

func (r ListFolderResp) Err() error {
	return APIError{Result: r.Result, Error: r.Error}.Err()
}

type FolderMeta struct {
	ID       string       `json:"id,omitempty"`
	FolderID uint64       `json:"folderid,omitempty"`
	Name     string       `json:"name,omitempty"`
	Path     string       `json:"path,omitempty"`
	IsFolder bool         `json:"isfolder,omitempty"`
	Created  string       `json:"created,omitempty"`
	Modified string       `json:"modified,omitempty"`
	Contents []FileObject `json:"contents,omitempty"`
}

type FileObject struct {
	ID          string `json:"id,omitempty"`
	Name        string `json:"name"`
	FolderID    uint64 `json:"folderid,omitempty"`
	FileID      uint64 `json:"fileid,omitempty"`
	ParentID    uint64 `json:"parentfolderid,omitempty"`
	IsFolder    bool   `json:"isfolder"`
	Size        uint64 `json:"size,omitempty"`
	Created     string `json:"created,omitempty"`
	Modified    string `json:"modified,omitempty"`
	ContentType string `json:"contenttype,omitempty"`
	Path        string `json:"path,omitempty"`
}

type GetFileLinkResp struct {
	Result  int      `json:"result"`
	Error   string   `json:"error"`
	Hosts   []string `json:"hosts,omitempty"`
	Path    string   `json:"path,omitempty"`
	Expires string   `json:"expires,omitempty"`
}

func (r GetFileLinkResp) Err() error {
	return APIError{Result: r.Result, Error: r.Error}.Err()
}

func parsePCloudTime(value string) time.Time {
	value = strings.TrimSpace(value)
	if value == "" {
		return time.Time{}
	}
	for _, layout := range []string{time.RFC1123Z, time.RFC1123, "Mon, 02 Jan 2006 15:04:05 -0700"} {
		if t, err := time.Parse(layout, value); err == nil {
			return t
		}
	}
	return time.Time{}
}

func normalizeFolderID(id string) string {
	n := numericID(id)
	if n == "" {
		return ""
	}
	return "d" + n
}

func normalizeFileID(id string) string {
	n := numericID(id)
	if n == "" {
		return ""
	}
	return "f" + n
}

func numericID(id string) string {
	id = strings.TrimSpace(id)
	if len(id) > 1 && (id[0] == 'd' || id[0] == 'f') && isDigits(id[1:]) {
		return id[1:]
	}
	if isDigits(id) {
		return id
	}
	return ""
}

func isDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

func (f FileObject) Object(parentPath string) (model.Obj, error) {
	name := strings.TrimSpace(f.Name)
	if name == "" {
		return nil, fmt.Errorf("pCloud returned an object without a name")
	}

	obj := &model.Object{
		Name:     name,
		Path:     joinObjectPath(parentPath, name),
		Size:     int64(f.Size),
		Modified: parsePCloudTime(f.Modified),
		Ctime:    parsePCloudTime(f.Created),
		IsFolder: f.IsFolder,
	}

	if f.IsFolder {
		if f.FolderID == 0 {
			return nil, fmt.Errorf("folder %s has no folderid", name)
		}
		obj.ID = normalizeFolderID(strconv.FormatUint(f.FolderID, 10))
	} else {
		if f.FileID == 0 {
			return nil, fmt.Errorf("file %s has no fileid", name)
		}
		obj.ID = normalizeFileID(strconv.FormatUint(f.FileID, 10))
	}
	return obj, nil
}

func joinObjectPath(parent, name string) string {
	if parent == "" {
		return ""
	}
	if parent == "/" {
		return "/" + name
	}
	return strings.TrimSuffix(parent, "/") + "/" + name
}
