package pixeldrain

import (
	"fmt"
	"strings"
	"time"
)

// apiError is the success/error envelope shared by every JSON API endpoint.
type apiError struct {
	Success bool   `json:"success"`
	Value   string `json:"value"`
	Message string `json:"message"`
}

// Err returns an error when the response indicates failure. The stable machine
// readable code is in Value, the human readable text in Message.
func (r apiError) Err() error {
	if r.Success {
		return nil
	}
	msg := strings.TrimSpace(r.Message)
	if msg == "" {
		msg = strings.TrimSpace(r.Value)
	}
	if msg == "" {
		msg = "request failed"
	}
	return fmt.Errorf("Pixeldrain: %s", msg)
}

// user is the response of GET /user.
type user struct {
	ID             string   `json:"id"`
	Username       string   `json:"username"`
	EmailAddresses []string `json:"email_addresses"`
	FileCount      int64    `json:"file_count"`
	CanUpload      bool     `json:"can_upload"`
	Subscription   struct {
		ID               string `json:"id"`
		Name             string `json:"name"`
		FileSizeLimit    int64  `json:"file_size_limit"`
		FilesystemAccess bool   `json:"filesystem_access"`
	} `json:"subscription"`
}

// fileInfo is a file object, as returned by GET /file/{id}/info and as the
// elements of GET /user/files.
type fileInfo struct {
	ID            string    `json:"id"`
	Name          string    `json:"name"`
	Size          int64     `json:"size"`
	DateUpload    time.Time `json:"date_upload"`
	DateLastView  time.Time `json:"date_last_view"`
	MimeType      string    `json:"mime_type"`
	ThumbnailHref string    `json:"thumbnail_href"`
	HashSHA256    string    `json:"hash_sha256"`
}

// userFilesResp is the response of GET /user/files.
type userFilesResp struct {
	Files []fileInfo `json:"files"`
}

// uploadResp is the response of PUT /file/{name}: the success/error envelope
// plus the full file info of the newly uploaded file.
type uploadResp struct {
	apiError
	fileInfo
}
