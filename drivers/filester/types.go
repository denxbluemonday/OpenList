package filester

import (
	"fmt"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

// baseResp is the common envelope: {"success": bool, "message": string}.
type baseResp struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}

func (b baseResp) Err() error {
	if b.Success {
		return nil
	}
	if msg := strings.TrimSpace(b.Message); msg != "" {
		return fmt.Errorf("Filester: %s", msg)
	}
	return fmt.Errorf("Filester: request failed")
}

// accountResp is the response of GET /api/v1/account.
type accountResp struct {
	baseResp
	Data struct {
		ID               int64  `json:"id"`
		Username         string `json:"username"`
		StorageUsed      int64  `json:"storage_used"`
		StorageLimit     int64  `json:"storage_limit"`
		FilesCount       int    `json:"files_count"`
		FoldersCount     int    `json:"folders_count"`
		APIRequestsToday int    `json:"api_requests_today"`
	} `json:"data"`
}

// listFilesResp is the response of GET /api/v1/files.
type listFilesResp struct {
	baseResp
	Data       []fileEntry `json:"data"`
	Pagination struct {
		Page    int `json:"page"`
		Pages   int `json:"pages"`
		PerPage int `json:"per_page"`
		Total   int `json:"total"`
	} `json:"pagination"`
}

type fileEntry struct {
	ID           int64  `json:"id"`
	UUID         string `json:"uuid"`
	Name         string `json:"name"`
	Size         int64  `json:"size"`
	Type         string `json:"type"`
	URL          string `json:"url"`
	FolderID     string `json:"folder_id"`
	CreatedAt    string `json:"created_at"`
	Downloads    int    `json:"downloads"`
	HasThumbnail bool   `json:"has_thumbnail"`
	Views        int    `json:"views"`
}

// object converts an API file entry into a model.Obj. The Filester slug (used
// as the object ID) is the last segment of the file url, e.g. ".../d/UrbYOjM".
func (f fileEntry) object(parentPath string) (model.Obj, error) {
	name := strings.TrimSpace(f.Name)
	if name == "" {
		return nil, fmt.Errorf("Filester: a file has no name")
	}
	id := slugFromURL(f.URL)
	if id == "" {
		id = strings.TrimSpace(f.UUID)
	}
	if id == "" {
		return nil, fmt.Errorf("Filester: file %q has no slug or uuid", name)
	}
	return &model.Object{
		ID:       id,
		Path:     joinObjectPath(parentPath, name),
		Name:     name,
		Size:     f.Size,
		Modified: parseFilesterTime(f.CreatedAt),
		IsFolder: false,
	}, nil
}

// foldersResp is the response of GET /api/v1/folders.
type foldersResp struct {
	baseResp
	Data []folderEntry `json:"data"`
}

type folderEntry struct {
	ID          string  `json:"id"`
	Name        string  `json:"name"`
	Public      bool    `json:"public"`
	FileCount   int     `json:"file_count"`
	FolderCount int     `json:"folder_count"`
	CreatedAt   string  `json:"created_at"`
	Parent      *string `json:"parent"`
	ParentID    *string `json:"parent_id"`
}

func (fo folderEntry) object(parentPath string) (model.Obj, error) {
	name := strings.TrimSpace(fo.Name)
	if name == "" {
		return nil, fmt.Errorf("Filester: a folder has no name")
	}
	id := strings.TrimSpace(fo.ID)
	if id == "" {
		return nil, fmt.Errorf("Filester: folder %q has no id", name)
	}
	return &model.Object{
		ID:       id,
		Path:     joinObjectPath(parentPath, name),
		Name:     name,
		Modified: parseFilesterTime(fo.CreatedAt),
		IsFolder: true,
	}, nil
}

// parentOf returns the folder's parent identifier ("" when top-level).
func (fo folderEntry) parentOf() string {
	if fo.ParentID != nil {
		return strings.TrimSpace(*fo.ParentID)
	}
	if fo.Parent != nil {
		return strings.TrimSpace(*fo.Parent)
	}
	return ""
}

// downloadTokenResp is the response of POST /v2/api/public/download.
type downloadTokenResp struct {
	Success   bool   `json:"success"`
	Message   string `json:"message"`
	ExpiresIn int    `json:"expires_in"`
	File      string `json:"file"`
	Name      string `json:"name"`
	Server    string `json:"server"`
	Token     string `json:"token"`
}

// createFolderResp is the response of POST /api/v1/folder.
type createFolderResp struct {
	baseResp
	Data struct {
		Identifier  string `json:"identifier"`
		Name        string `json:"name"`
		Parent      string `json:"parent"`
		HasPassword bool   `json:"hasPassword"`
	} `json:"data"`
}

// uploadResp is the response of POST /api/v1/upload.
type uploadResp struct {
	baseResp
	Slug         string `json:"slug"`
	URL          string `json:"url"`
	FileID       int64  `json:"file_id"`
	ThumbnailURL string `json:"thumbnail_url"`
}

// deleteResp is the response of /file/delete and /folder/delete.
type deleteResp struct {
	baseResp
	TotalProcessed    int `json:"total_processed"`
	SuccessfulDeletes int `json:"successful_deletes"`
	FailedDeletes     int `json:"failed_deletes"`
	FilesDeleted      int `json:"files_deleted"`
}
