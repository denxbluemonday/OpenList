package dosya

import (
	"fmt"
	"strings"
)

// baseResp is the envelope every dosya.dev JSON response carries.
type baseResp struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

// Err returns an error when the API answered 2xx with ok=false.
func (r baseResp) Err(what string) error {
	if r.OK {
		return nil
	}
	msg := strings.TrimSpace(r.Error)
	if msg == "" {
		msg = "request was not successful"
	}
	return fmt.Errorf("Dosya: %s: %s", what, msg)
}

// apiError is a non-2xx response. StatusCode and Status come from the HTTP
// response; ErrorCode is the machine-readable code the API sets on the errors a
// client is expected to act on (e.g. "concurrent_upload_limit").
type apiError struct {
	StatusCode           int    `json:"-"`
	Status               string `json:"-"`
	OK                   bool   `json:"ok"`
	Message              string `json:"error"`
	ErrorCode            string `json:"error_code,omitempty"`
	MaxConcurrentUploads int    `json:"max_concurrent_uploads,omitempty"`
}

func (e *apiError) Error() string {
	out := fmt.Sprintf("Dosya: HTTP %d (%s)", e.StatusCode, e.Status)
	if e.Message != "" {
		out += ": " + e.Message
	}
	if e.ErrorCode != "" {
		out += " (" + e.ErrorCode + ")"
	}
	return out
}

// fileItem is a file record returned by GET /api/files.
type fileItem struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	SizeBytes   int64   `json:"size_bytes"`
	MimeType    string  `json:"mime_type"`
	Extension   string  `json:"extension"`
	Region      string  `json:"region"`
	CreatedAt   float64 `json:"created_at"`
	UpdatedAt   float64 `json:"updated_at"`
	FolderID    *string `json:"folder_id"`
	IsSynced    int     `json:"is_synced"`
	ContentHash string  `json:"content_hash"`
}

// folderItem is a folder record returned by GET /api/files.
type folderItem struct {
	ID        string  `json:"id"`
	Name      string  `json:"name"`
	ParentID  *string `json:"parent_id"`
	CreatedAt float64 `json:"created_at"`
	FileCount int     `json:"file_count"`
	IsSynced  int     `json:"is_synced"`
}

// pagination describes which page of files a listResp holds. Folders are
// returned in full on every page, so only the files are paged.
type pagination struct {
	Page       int `json:"page"`
	PerPage    int `json:"per_page"`
	TotalFiles int `json:"total_files"`
	TotalPages int `json:"total_pages"`
}

// listResp is the response of GET /api/files.
type listResp struct {
	baseResp
	Files      []fileItem   `json:"files"`
	Folders    []folderItem `json:"folders"`
	Pagination pagination   `json:"pagination"`
}

// workspace is one entry of GET /api/workspaces.
type workspace struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// workspaceListResp is the response of GET /api/workspaces.
type workspaceListResp struct {
	baseResp
	Workspaces []workspace `json:"workspaces"`
}

// workspaceInfoResp is the response of GET /api/workspaces/:id.
type workspaceInfoResp struct {
	baseResp
	Storage struct {
		Used  int64 `json:"used"`
		Total int64 `json:"total"`
		Free  int64 `json:"free"`
	} `json:"storage"`
}

// createFolderResp is the response of POST /api/folders.
type createFolderResp struct {
	baseResp
	Folder struct {
		ID          string  `json:"id"`
		Name        string  `json:"name"`
		ParentID    *string `json:"parent_id"`
		WorkspaceID string  `json:"workspace_id"`
	} `json:"folder"`
}

// deleteFileResp is the response of DELETE /api/files/:id. ?permanent=1 trashes
// and purges the file in one request on today's API; a server that predates the
// flag only trashes it and answers permanent=false, so a second DELETE is
// needed to purge it.
type deleteFileResp struct {
	baseResp
	Permanent bool `json:"permanent"`
}

// deleteFolderResp is the response of DELETE /api/folders/:id. A big subtree is
// purged in bounded passes (complete=false), so the caller keeps calling until
// the purge is complete.
type deleteFolderResp struct {
	baseResp
	Permanent      bool `json:"permanent"`
	Complete       bool `json:"complete"`
	Remaining      int  `json:"remaining"`
	FilesAffected  int  `json:"files_affected"`
	FoldersRemoved int  `json:"folders_removed"`
}

// copyFileResp is the response of POST /api/files/:id/copy.
type copyFileResp struct {
	baseResp
	FileID string `json:"file_id"`
	Name   string `json:"name"`
}

// uploadInitResp is the response of POST /api/upload/init. A small file gets
// resumable=null and goes up in a single PUT; a bigger one carries the
// multipart layout the server picked.
type uploadInitResp struct {
	baseResp
	SessionID string           `json:"session_id"`
	UploadURL string           `json:"upload_url"`
	Resumable *uploadResumable `json:"resumable"`
}

// uploadResumable is the multipart layout returned by POST /api/upload/init.
type uploadResumable struct {
	PartSize      int64  `json:"part_size"`
	TotalParts    int    `json:"total_parts"`
	PartUploadURL string `json:"part_upload_url"`
	CompleteURL   string `json:"complete_url"`
	StatusURL     string `json:"status_url"`
}

// uploadPartResp is the response of PUT /api/upload/:sid/part/:n.
type uploadPartResp struct {
	baseResp
	PartNumber     int    `json:"part_number"`
	ETag           string `json:"etag"`
	BytesUploaded  int64  `json:"bytes_uploaded"`
	PartsCompleted int    `json:"parts_completed"`
	TotalParts     int    `json:"total_parts"`
}

// uploadCompleteResp is the response of PUT /api/upload/:sid (single-shot) and
// POST /api/upload/:sid/complete (multipart).
type uploadCompleteResp struct {
	baseResp
	File struct {
		ID          string  `json:"id"`
		Name        string  `json:"name"`
		SizeBytes   int64   `json:"size_bytes"`
		MimeType    string  `json:"mime_type"`
		Extension   string  `json:"extension"`
		Region      string  `json:"region"`
		Version     int     `json:"version"`
		CreatedAt   float64 `json:"created_at"`
		ContentHash string  `json:"content_hash"`
	} `json:"file"`
}
