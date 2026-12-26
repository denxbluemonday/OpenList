package patrins

import "strings"

// apiError is the error envelope returned by the Patrins API.
type apiError struct {
	Error string `json:"error"`
}

func (e apiError) message() string {
	return strings.TrimSpace(e.Error)
}

// authMeResp is the response of GET /api/auth/me. It is only used to validate
// the credentials during Init.
type authMeResp struct {
	User struct {
		ID           string `json:"id"`
		Email        string `json:"email"`
		Username     string `json:"username"`
		Plan         string `json:"plan"`
		StorageUsed  int64  `json:"storage_used"`
		StorageLimit int64  `json:"storage_limit"`
	} `json:"user"`
}

// folderListResp is the response of GET /api/folders.
type folderListResp struct {
	Folders []folderEntry `json:"folders"`
}

// folderEntry is a folder as returned by GET /api/folders. The API exposes at
// least the id and name; timestamps are read from either the camelCase or the
// snake_case key.
type folderEntry struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	ParentID       string `json:"parentId"`
	CreatedAt      string `json:"createdAt"`
	CreatedAtSnake string `json:"created_at"`
}

// createdTime returns the folder creation timestamp from whichever key carried it.
func (f folderEntry) createdTime() string {
	if strings.TrimSpace(f.CreatedAt) != "" {
		return f.CreatedAt
	}
	return f.CreatedAtSnake
}

// filesResp is the response of GET /api/files/folder(/:id).
type filesResp struct {
	Files   []fileEntry `json:"files"`
	Total   int         `json:"total"`
	HasMore bool        `json:"hasMore"`
}

// fileEntry is a file as returned by GET /api/files/folder(/:id).
type fileEntry struct {
	ID           string `json:"id"`
	Name         string `json:"name"`
	OriginalName string `json:"original_name"`
	SizeBytes    int64  `json:"sizeBytes"`
	MimeType     string `json:"mimeType"`
	CreatedAt    string `json:"createdAt"`
	UpdatedAt    string `json:"updatedAt"`
}

// name returns the file name, preferring the "original_name" key when present.
func (f fileEntry) name() string {
	if n := strings.TrimSpace(f.OriginalName); n != "" {
		return n
	}
	return strings.TrimSpace(f.Name)
}

// downloadTokenResp is the response of POST /api/download/:id/token.
type downloadTokenResp struct {
	Success     bool   `json:"success"`
	DownloadURL string `json:"downloadUrl"`
	ExpiresIn   string `json:"expiresIn"`
	Error       string `json:"error"`
}

// folderCreateResp is the response of POST /api/folders.
type folderCreateResp struct {
	Success bool        `json:"success"`
	Folder  folderEntry `json:"folder"`
	Error   string      `json:"error"`
}

// renameResp is the response of the rename endpoints
// (PATCH /api/folders/:id and PATCH /api/files/:id/rename).
type renameResp struct {
	Success bool   `json:"success"`
	Name    string `json:"name"`
	Error   string `json:"error"`
}

// uploadInitResp is the response of POST /api/upload-direct/init.
type uploadInitResp struct {
	UploadID   string `json:"uploadId"`
	StoredName string `json:"storedName"`
	UploadURL  string `json:"uploadUrl"`
	Error      string `json:"error"`
}

// uploadFinalizeResp is the response of POST /api/upload-finalize.
type uploadFinalizeResp struct {
	Success bool   `json:"success"`
	Error   string `json:"error"`
	File    struct {
		ID   string `json:"id"`
		Name string `json:"name"`
		Size int64  `json:"size"`
	} `json:"file"`
}
