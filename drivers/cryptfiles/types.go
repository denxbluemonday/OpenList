package cryptfiles

// API response envelopes and internal models.

type accountResp struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Data    struct {
		ID          int64  `json:"id"`
		Name        string `json:"name"`
		Email       string `json:"email"`
		AccountType string `json:"account_type"`
	} `json:"data"`
}

type masterKeyResp struct {
	Success            bool   `json:"success"`
	Message            string `json:"message"`
	EncryptedMasterKey string `json:"encrypted_master_key"`
	MasterKeySalt      string `json:"master_key_salt"`
	MasterKeyNonce     string `json:"master_key_nonce"`
}

type apiFolder struct {
	ID             string  `json:"id"`
	ParentFolderID *string `json:"parent_folder_id"`
	Name           string  `json:"name"`
	DisplayOrder   int64   `json:"display_order"`
	CreatedAt      string  `json:"created_at"`
	UpdatedAt      string  `json:"updated_at"`
	FileCount      int64   `json:"file_count"`
	SubfolderCount int64   `json:"subfolder_count"`
}

type foldersResp struct {
	Success bool        `json:"success"`
	Message string      `json:"message"`
	Data    []apiFolder `json:"data"`
}

type fileKey struct {
	FileID            string  `json:"file_id"`
	EncryptedFragment string  `json:"encrypted_fragment"`
	FragmentNonce     string  `json:"fragment_nonce"`
	FolderID          *string `json:"folder_id"`
	FileStatus        string  `json:"file_status"`
	Owned             *bool   `json:"owned"`
	UpdatedAt         string  `json:"updated_at"`
}

type fileKeysResp struct {
	Success    bool               `json:"success"`
	Message    string             `json:"message"`
	Keys       map[string]fileKey `json:"keys"`
	NextCursor string             `json:"next_cursor"`
	HasMore    bool               `json:"has_more"`
}

type downloadHeadResp struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Data    struct {
		FileID            string `json:"file_id"`
		FileSize          int64  `json:"file_size"`
		FileSizeEncrypted int64  `json:"file_size_encrypted"`
		ChunkCount        int64  `json:"chunk_count"`
		ChunkSize         int64  `json:"chunk_size"`
		Status            string `json:"status"`
	} `json:"data"`
}

// fragmentMeta is the decrypted key fragment stored per file.
// v2 fragments additionally carry Mtime (milliseconds) and the plaintext SHA256.
type fragmentMeta struct {
	DEK      string `json:"dek"`
	Filename string `json:"filename"`
	Size     int64  `json:"size"`
	Mime     string `json:"mime"`
	Mtime    int64  `json:"mtime"`
	SHA256   string `json:"sha256"`
	Version  int    `json:"version,omitempty"`
}

// chunkHeaders holds the per-chunk download metadata returned by the API.
type chunkHeaders struct {
	URL   string
	Nonce []byte
	AAD   []byte
}

// MethodCryptfilesChunks is the driver.Other method used by Egress Node proxy
// nodes to fetch a file's chunk layout and per-chunk presigned download data.
const MethodCryptfilesChunks = "cryptfiles_chunks"

// cryptfilesChunkInfo is one chunk's presigned download metadata.
type cryptfilesChunkInfo struct {
	Index int    `json:"index"`
	URL   string `json:"url"`
	Nonce string `json:"nonce"`
	AAD   string `json:"aad"`
}

// cryptfilesChunksResponse is the manifest returned to proxy nodes.
type cryptfilesChunksResponse struct {
	FileID     string                `json:"file_id"`
	ChunkSize  int64                 `json:"chunk_size"`
	ChunkCount int64                 `json:"chunk_count"`
	FileSize   int64                 `json:"file_size"`
	Chunks     []cryptfilesChunkInfo `json:"chunks"`
}

// --- Write API request bodies -------------------------------------------------

// initUploadReq is the body of POST /sync/files/init. Only the size and chunk
// layout are sent: never the file name or keys.
type initUploadReq struct {
	FileSize   int64   `json:"file_size"`
	ChunkCount int64   `json:"chunk_count"`
	ChunkSize  int64   `json:"chunk_size"`
	FolderID   *string `json:"folder_id,omitempty"`
	IsVideo    *bool   `json:"is_video,omitempty"`
	ShareType  string  `json:"share_type,omitempty"`
}

// keyFragmentReq is the body of POST /sync/file-keys/{fileId}.
type keyFragmentReq struct {
	EncryptedFragment string `json:"encrypted_fragment"`
	FragmentNonce     string `json:"fragment_nonce"`
}

// --- Write API responses ------------------------------------------------------

// apiInitResp is the response of POST /sync/files/init.
type apiInitResp struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Data    struct {
		FileID     string `json:"file_id"`
		ChunkCount int64  `json:"chunk_count"`
		Status     string `json:"status"`
	} `json:"data"`
}

// apiChunkUploadResp is the response of the chunk upload endpoint.
type apiChunkUploadResp struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Data    struct {
		ChunkIndex int64 `json:"chunk_index"`
		IsUploaded bool  `json:"is_uploaded"`
	} `json:"data"`
}

// apiUploadStatusResp is the response of GET /sync/files/{fileId}/status.
type apiUploadStatusResp struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
	Data    struct {
		FileID               string  `json:"file_id"`
		Status               string  `json:"status"`
		TotalChunks          int64   `json:"total_chunks"`
		UploadedChunks       int64   `json:"uploaded_chunks"`
		UploadedChunkIndices []int64 `json:"uploaded_chunk_indices"`
		ProgressPercentage   float64 `json:"progress_percentage"`
	} `json:"data"`
}

// apiFolderResp wraps a single folder (POST /folders, PATCH /folders/{folderId}).
type apiFolderResp struct {
	Success bool      `json:"success"`
	Message string    `json:"message"`
	Data    apiFolder `json:"data"`
}

// apiFileData mirrors the File schema returned by the Files endpoints.
type apiFileData struct {
	ID         string  `json:"id"`
	FolderID   *string `json:"folder_id"`
	Status     string  `json:"status"`
	IsVideo    bool    `json:"is_video"`
	MimeType   *string `json:"mime_type"`
	FileSize   int64   `json:"file_size"`
	ChunkSize  int64   `json:"chunk_size"`
	ChunkCount int64   `json:"chunk_count"`
	UpdatedAt  string  `json:"updated_at"`
}

// apiFileResp wraps a single file (PATCH /files/{fileId}).
type apiFileResp struct {
	Success bool        `json:"success"`
	Message string      `json:"message"`
	Data    apiFileData `json:"data"`
}

// apiSuccessResp is the shared {success, message} envelope.
type apiSuccessResp struct {
	Success bool   `json:"success"`
	Message string `json:"message"`
}
