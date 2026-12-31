package udrop

import (
	"bytes"
	"encoding/json"
	"strings"
)

// flexString unmarshals a JSON string or number into a string. UDrop
// (YetiShare) returns ids and sizes as JSON numbers in some responses and as
// JSON strings in others (its own documentation shows strings, the live API
// returns numbers), so a plain string field would fail to decode.
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	b = bytes.TrimSpace(b)
	if len(b) == 0 || string(b) == "null" {
		*f = ""
		return nil
	}
	if b[0] == '"' {
		var s string
		if err := json.Unmarshal(b, &s); err != nil {
			return err
		}
		*f = flexString(s)
		return nil
	}
	*f = flexString(string(b))
	return nil
}

func (f flexString) String() string { return string(f) }

// baseResp is the envelope shared by every UDrop API response. Note that the
// API usually returns HTTP 200 even for errors, signalling them through
// _status == "error" and a human readable "response" message. A few error
// samples put the flag in a plain "status" field, so both are read.
type baseResp struct {
	Status      string `json:"_status"`
	Response    string `json:"response"`
	Datetime    string `json:"_datetime"`
	StatusPlain string `json:"status"`
}

func (b baseResp) Err() error {
	status := strings.TrimSpace(b.Status)
	if status == "" {
		status = strings.TrimSpace(b.StatusPlain)
	}
	if status == "" || strings.EqualFold(status, "success") {
		return nil
	}
	if msg := strings.TrimSpace(b.Response); msg != "" {
		return &apiError{msg: msg}
	}
	return &apiError{msg: "request failed"}
}

type apiError struct{ msg string }

func (e *apiError) Error() string { return "Udrop: " + e.msg }

// authorizeResp is the response of POST /authorize.
type authorizeResp struct {
	baseResp
	Data struct {
		AccessToken string     `json:"access_token"`
		AccountID   flexString `json:"account_id"`
	} `json:"data"`
}

// accountInfoResp is the response of POST /account/info. It is only used to
// validate the keys during Init.
type accountInfoResp struct {
	baseResp
	Data struct {
		ID       flexString `json:"id"`
		Username string     `json:"username"`
		Email    string     `json:"email"`
		Status   string     `json:"status"`
	} `json:"data"`
}

// folderEntry is a folder returned by /folder/listing (and /folder/create,
// /folder/info, /folder/edit).
type folderEntry struct {
	ID           flexString  `json:"id"`
	ParentID     *flexString `json:"parentId"`
	FolderName   string      `json:"folderName"`
	TotalSize    flexString  `json:"totalSize"`
	IsPublic     flexString  `json:"isPublic"`
	DateAdded    *string     `json:"date_added"`
	DateUpdated  *string     `json:"date_updated"`
	Status       string      `json:"status"`
	ChildFolders flexString  `json:"child_folder_count"`
	FileCount    flexString  `json:"file_count"`
}

// fileEntry is a file returned by /folder/listing (and the write endpoints).
type fileEntry struct {
	ID           flexString  `json:"id"`
	Filename     string      `json:"filename"`
	ShortURL     string      `json:"shortUrl"`
	FileType     string      `json:"fileType"`
	Extension    string      `json:"extension"`
	FileSize     flexString  `json:"fileSize"`
	Status       string      `json:"status"`
	Downloads    flexString  `json:"downloads"`
	FolderID     *flexString `json:"folderId"`
	UploadedDate *string     `json:"uploadedDate"`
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
		FileID      flexString `json:"file_id"`
		ShortURL    string     `json:"short_url"`
		Filename    string     `json:"filename"`
		DownloadURL string     `json:"download_url"`
	} `json:"data"`
}

// createFolderResp is the response of POST /folder/create.
type createFolderResp struct {
	baseResp
	Data folderEntry `json:"data"`
}

// copyResp is the response of POST /file/copy.
type copyResp struct {
	baseResp
	NewFile struct {
		Data fileEntry `json:"data"`
	} `json:"new_file"`
}

// uploadResp is the response of POST /file/upload: an array of uploaded files.
type uploadResp struct {
	baseResp
	Data []uploadedFile `json:"data"`
}

type uploadedFile struct {
	Name       string     `json:"name"`
	Size       flexString `json:"size"`
	Type       string     `json:"type"`
	Error      string     `json:"error"`
	FileID     flexString `json:"file_id"`
	ShortURL   string     `json:"short_url"`
	UniqueHash string     `json:"unique_hash"`
}
