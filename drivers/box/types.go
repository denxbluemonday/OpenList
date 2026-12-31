package box

import (
	"fmt"
	"time"
)

const (
	itemTypeFile    = "file"
	itemTypeFolder  = "folder"
	itemTypeWebLink = "web_link"
)

// BoxItem is a single entry returned by the Box API.
type BoxItem struct {
	Type       string    `json:"type"`
	ID         string    `json:"id"`
	Name       string    `json:"name"`
	Size       int64     `json:"size"`
	SHA1       string    `json:"sha1"`
	ModifiedAt time.Time `json:"modified_at"`
	CreatedAt  time.Time `json:"created_at"`
}

// BoxFolderItemsResponse is the response body of GET /folders/{id}/items.
type BoxFolderItemsResponse struct {
	TotalCount int64     `json:"total_count"`
	Entries    []BoxItem `json:"entries"`
	Offset     int64     `json:"offset"`
	Limit      int64     `json:"limit"`
}

// Parent identifies the folder an item lives in.
type Parent struct {
	ID string `json:"id"`
}

// CreateFolder is the request body of POST /folders.
type CreateFolder struct {
	Name   string `json:"name"`
	Parent Parent `json:"parent"`
}

// UpdateMove is the request body of PUT /files/{id} and PUT /folders/{id}.
// Name renames the item, Parent moves it; omitted fields are left untouched.
type UpdateMove struct {
	Name   string  `json:"name,omitempty"`
	Parent *Parent `json:"parent,omitempty"`
}

// CopyItem is the request body of POST /files/{id}/copy and
// POST /folders/{id}/copy.
type CopyItem struct {
	Name   string `json:"name,omitempty"`
	Parent Parent `json:"parent"`
}

// UploadAttributes is the "attributes" part of a multipart upload request.
// The timestamps are pre-formatted RFC3339 strings because Box rejects the
// nanosecond precision produced by encoding a time.Time directly.
type UploadAttributes struct {
	Name              string  `json:"name,omitempty"`
	Parent            *Parent `json:"parent,omitempty"`
	ContentCreatedAt  string  `json:"content_created_at,omitempty"`
	ContentModifiedAt string  `json:"content_modified_at,omitempty"`
}

// UploadSessionRequest is the request body used to create an upload session.
type UploadSessionRequest struct {
	FolderID string `json:"folder_id,omitempty"` // omitted when uploading a new version
	FileSize int64  `json:"file_size"`
	FileName string `json:"file_name,omitempty"` // omitted when uploading a new version
}

// UploadSessionEndpoints holds the URLs returned for an upload session.
type UploadSessionEndpoints struct {
	ListParts  string `json:"list_parts"`
	Commit     string `json:"commit"`
	UploadPart string `json:"upload_part"`
	Status     string `json:"status"`
	Abort      string `json:"abort"`
}

// UploadSessionResponse is the response body of POST /files/upload_sessions.
type UploadSessionResponse struct {
	ID                string                 `json:"id"`
	Type              string                 `json:"type"`
	PartSize          int64                  `json:"part_size"`
	TotalParts        int                    `json:"total_parts"`
	NumPartsProcessed int                    `json:"num_parts_processed"`
	SessionEndpoints  UploadSessionEndpoints `json:"session_endpoints"`
	SessionExpiresAt  time.Time              `json:"session_expires_at"`
}

// Part describes an uploaded part returned by the upload part call.
type Part struct {
	PartID string `json:"part_id"`
	Offset int64  `json:"offset"`
	Size   int64  `json:"size"`
	Sha1   string `json:"sha1"`
}

// UploadPartResponse is the response body of the upload part call.
type UploadPartResponse struct {
	Part Part `json:"part"`
}

// CommitUploadAttributes carries the timestamps of a committed upload.
// As with UploadAttributes these are pre-formatted RFC3339 strings.
type CommitUploadAttributes struct {
	ContentCreatedAt  string `json:"content_created_at,omitempty"`
	ContentModifiedAt string `json:"content_modified_at,omitempty"`
}

// CommitUpload is the request body of the commit upload call.
type CommitUpload struct {
	Parts      []Part                 `json:"parts"`
	Attributes CommitUploadAttributes `json:"attributes"`
}

// TokenResponse is the response body of the Box OAuth2 token endpoint.
type TokenResponse struct {
	AccessToken  string `json:"access_token"`
	ExpiresIn    int64  `json:"expires_in"`
	TokenType    string `json:"token_type"`
	RefreshToken string `json:"refresh_token"`
}

// ErrorResponse is the Box API error payload.
type ErrorResponse struct {
	Type    string `json:"type"`
	Status  int    `json:"status"`
	Code    string `json:"code"`
	Message string `json:"message"`
}

// Err converts the API error payload into a Go error, returning nil when the
// payload does not carry any error information.
func (e ErrorResponse) Err() error {
	if e.Message != "" {
		return fmt.Errorf("box: %s", e.Message)
	}
	if e.Code != "" {
		return fmt.Errorf("box: %s", e.Code)
	}
	return nil
}
