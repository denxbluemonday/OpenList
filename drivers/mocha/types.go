package mocha

import "fmt"

// listResp is the response of GET /api/files. Files and folders are the direct
// children of the requested path; folderSizes/folderDates carry the metadata
// for the names in "folders" and repeat on every page.
type listResp struct {
	Files       []fileEntry       `json:"files"`
	Folders     []string          `json:"folders"`
	FolderSizes map[string]int64  `json:"folderSizes"`
	FolderDates map[string]string `json:"folderDates"`
	Path        string            `json:"path"`
	NextCursor  *string           `json:"nextCursor"`
	HasMore     bool              `json:"hasMore"`
	Limit       int               `json:"limit"`
}

// fileEntry is a single file record returned by GET /api/files.
type fileEntry struct {
	ID           string  `json:"id"`
	FileName     string  `json:"file_name"`
	OriginalName string  `json:"original_name"`
	Path         string  `json:"path"`
	Size         int64   `json:"size"`
	MimeType     string  `json:"mime_type"`
	CreatedAt    string  `json:"created_at"`
	MD5          *string `json:"md5"`
	Status       string  `json:"status"`
}

// presignedResp is the response of GET /api/files/presigned.
type presignedResp struct {
	URL         string `json:"url"`
	ExpiresIn   int    `json:"expiresIn"`
	Disposition string `json:"disposition"`
}

// statusResp is the generic {"success": bool} / {"ok": bool} envelope returned
// by the write endpoints (rename, delete, folder create). The flags are
// pointers so an absent flag is not mistaken for an explicit false.
type statusResp struct {
	Success *bool `json:"success"`
	OK      *bool `json:"ok"`
}

// Err returns an error when a present success/ok flag is explicitly false.
func (s statusResp) Err(what string) error {
	if s.Success != nil && !*s.Success {
		return fmt.Errorf("Mocha: %s did not succeed", what)
	}
	if s.OK != nil && !*s.OK {
		return fmt.Errorf("Mocha: %s did not succeed", what)
	}
	return nil
}

// multipartInitResp is the response of POST /api/files/multipart/init.
type multipartInitResp struct {
	UploadID              string `json:"uploadId"`
	Key                   string `json:"key"`
	NodeID                string `json:"nodeId"`
	OriginalName          string `json:"originalName"`
	PartSizeBytes         int64  `json:"partSizeBytes"`
	DirectPartSizeBytes   int64  `json:"directPartSizeBytes"`
	PartUploadConcurrency int    `json:"partUploadConcurrency"`
	DirectPartUpload      bool   `json:"directPartUpload"`
}

// multipartPresignedResp is the response of POST /api/files/multipart/presigned.
type multipartPresignedResp struct {
	URLs []struct {
		PartNumber int    `json:"partNumber"`
		URL        string `json:"url"`
	} `json:"urls"`
}

// uploadPart is one entry of the "parts" array sent to multipart/complete.
type uploadPart struct {
	PartNumber int    `json:"partNumber"`
	ETag       string `json:"etag"`
}

// multipartCompleteResp is the response of POST /api/files/multipart/complete.
type multipartCompleteResp struct {
	File fileEntry `json:"file"`
}

// relayPartResp is the response of PUT /api/files/multipart/part.
type relayPartResp struct {
	ETag string `json:"etag"`
}

// moveResp is the response of POST /api/files/move.
type moveResp struct {
	Success bool   `json:"success"`
	Type    string `json:"type"`
	FileID  string `json:"fileId"`
	ToPath  string `json:"toPath"`
}
