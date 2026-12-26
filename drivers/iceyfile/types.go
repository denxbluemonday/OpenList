package iceyfile

// baseResp is the envelope shared by every IceyFile API response. Note that
// the API usually returns HTTP 200 even for errors, signalling them through
// _status == "error" and a human readable "response" message.
type baseResp struct {
	Status   string `json:"_status"`
	Response string `json:"response"`
	Datetime string `json:"_datetime"`
}

func (b baseResp) Err() error {
	if b.Status == "" || b.Status == "success" {
		return nil
	}
	if msg := b.Response; msg != "" {
		return &apiError{msg: msg}
	}
	return &apiError{msg: "request failed"}
}

type apiError struct{ msg string }

func (e *apiError) Error() string { return "IceyFile: " + e.msg }

// authorizeResp is the response of POST /authorize.
type authorizeResp struct {
	baseResp
	Data struct {
		AccessToken string `json:"access_token"`
		AccountID   string `json:"account_id"`
	} `json:"data"`
}

// accountInfoResp is the response of POST /account/info. It is only used to
// validate the keys during Init.
type accountInfoResp struct {
	baseResp
	Data struct {
		ID       string `json:"id"`
		Username string `json:"username"`
		Email    string `json:"email"`
		Status   string `json:"status"`
	} `json:"data"`
}

// folderEntry is a folder returned by /folder/listing (and /folder/create,
// /folder/info, /folder/edit).
type folderEntry struct {
	ID               string  `json:"id"`
	ParentID         *string `json:"parentId"`
	FolderName       string  `json:"folderName"`
	TotalSize        string  `json:"totalSize"`
	IsPublic         string  `json:"isPublic"`
	DateAdded        *string `json:"date_added"`
	DateUpdated      *string `json:"date_updated"`
	Status           string  `json:"status"`
	TotalDownloads   int     `json:"total_downloads"`
	ChildFolderCount int     `json:"child_folder_count"`
	FileCount        int     `json:"file_count"`
}

// fileEntry is a file returned by /folder/listing (and the write endpoints).
type fileEntry struct {
	ID           string  `json:"id"`
	Filename     string  `json:"filename"`
	ShortURL     string  `json:"shortUrl"`
	FileType     string  `json:"fileType"`
	Extension    string  `json:"extension"`
	FileSize     string  `json:"fileSize"`
	Status       string  `json:"status"`
	Downloads    string  `json:"downloads"`
	FolderID     *string `json:"folderId"`
	UploadedDate string  `json:"uploadedDate"`
}

// listingResp is the response of POST /folder/listing.
type listingResp struct {
	baseResp
	Data struct {
		Folders []folderEntry `json:"folders"`
		Files   []fileEntry   `json:"files"`
	} `json:"data"`
}

// downloadResp is the response of POST /file/download.
type downloadResp struct {
	baseResp
	Data struct {
		FileID      string `json:"file_id"`
		Filename    string `json:"filename"`
		DownloadURL string `json:"download_url"`
	} `json:"data"`
}

// createFolderResp is the response of POST /folder/create.
type createFolderResp struct {
	baseResp
	Data folderEntry `json:"data"`
}

// uploadResp is the response of POST /file/upload: an array of uploaded files.
type uploadResp struct {
	baseResp
	Data []uploadedFile `json:"data"`
}

type uploadedFile struct {
	Name       string `json:"name"`
	Size       string `json:"size"`
	Type       string `json:"type"`
	Error      string `json:"error"`
	FileID     string `json:"file_id"`
	ShortURL   string `json:"short_url"`
	UniqueHash string `json:"unique_hash"`
}

// copyResp is the response of POST /file/copy.
type copyResp struct {
	baseResp
	NewFile struct {
		Data fileEntry `json:"data"`
	} `json:"new_file"`
}
