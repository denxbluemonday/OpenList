package datavaults

import (
	"fmt"
	"strings"
)

// statusMsg is the envelope shared by most DataVaults API responses. A status of
// 200 (or a missing status) means success; anything else carries an error
// message in "msg".
type statusMsg struct {
	Status int    `json:"status"`
	Msg    string `json:"msg"`
}

func (s statusMsg) Err() error {
	if s.Status == 0 || s.Status == 200 {
		return nil
	}
	if msg := strings.TrimSpace(s.Msg); msg != "" {
		return fmt.Errorf("DataVaults: %s (status %d)", msg, s.Status)
	}
	return fmt.Errorf("DataVaults: unexpected status %d", s.Status)
}

// accountInfoResp is the response of GET /account/info. It is only used to
// validate the API key during Init.
type accountInfoResp struct {
	statusMsg
	Result struct {
		Email         string `json:"email"`
		Balance       string `json:"balance"`
		StorageUsed   any    `json:"storage_used"`
		StorageLeft   any    `json:"storage_left"`
		PremiumExpire any    `json:"premium_expire"`
	} `json:"result"`
}

// folderListResp is the response of GET /folder/list, which lists the files and
// sub-folders of a single folder.
type folderListResp struct {
	statusMsg
	Result struct {
		Folders []folderEntry `json:"folders"`
		Files   []folderFile  `json:"files"`
	} `json:"result"`
}

type folderEntry struct {
	FldID int64   `json:"fld_id"`
	Name  string  `json:"name"`
	Code  *string `json:"code"`
}

// folderFile is a file entry returned by /folder/list. Note that it does NOT
// carry the file size; the size is resolved separately through /file/list.
type folderFile struct {
	FldID    int64  `json:"fld_id"`
	Name     string `json:"name"`
	FileCode string `json:"file_code"`
	Link     string `json:"link"`
	Uploaded string `json:"uploaded"`
}

// fileListResp is the response of GET /file/list. The endpoint ignores fld_id
// and returns every file of the account, but it is the only listing that
// carries the file size.
type fileListResp struct {
	statusMsg
	Result struct {
		Files        []listFile `json:"files"`
		ResultsTotal int        `json:"results_total"`
		Results      int        `json:"results"`
	} `json:"result"`
}

type listFile struct {
	Name      string `json:"name"`
	FileCode  string `json:"file_code"`
	Size      int64  `json:"size"`
	FldID     int64  `json:"fld_id"`
	Uploaded  string `json:"uploaded"`
	Public    int    `json:"public"`
	Link      string `json:"link"`
	Downloads int    `json:"downloads"`
}

// directLinkResp is the response of GET /file/direct_link.
type directLinkResp struct {
	statusMsg
	Result struct {
		URL  string `json:"url"`
		Size int64  `json:"size"`
	} `json:"result"`
}

// uploadServerResp is the response of GET /upload/server.
type uploadServerResp struct {
	statusMsg
	SessID string `json:"sess_id"`
	Result string `json:"result"`
}

// folderCreateResp is the response of GET /folder/create.
type folderCreateResp struct {
	statusMsg
	Result struct {
		FldID int64 `json:"fld_id"`
	} `json:"result"`
}

// cloneResp is the response of GET /file/clone.
type cloneResp struct {
	statusMsg
	Result struct {
		URL      string `json:"url"`
		FileCode string `json:"filecode"`
	} `json:"result"`
}

// uploadResult is one entry of the JSON array returned by the upload server.
type uploadResult struct {
	FileCode   string `json:"file_code"`
	FileStatus string `json:"file_status"`
}
