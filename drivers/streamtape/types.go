package streamtape

import (
	"fmt"
	"strings"
)

// apiResponse is the common Streamtape envelope: {"status":<int>,"msg":...,"result":...}.
// The HTTP status is 200 even for API-level errors, so err() inspects the
// envelope's status field instead.
type apiResponse[T any] struct {
	Status int    `json:"status"`
	Msg    string `json:"msg"`
	Result T      `json:"result"`
}

func (r apiResponse[T]) err() error {
	if r.Status == 200 {
		return nil
	}
	msg := strings.TrimSpace(r.Msg)
	if msg == "" {
		msg = "request failed"
	}
	return fmt.Errorf("Streamtape: %s (status %d)", msg, r.Status)
}

// apiStatus lets request() inspect the decoded envelope's status without
// knowing the concrete result type (used for the 429 rate-limit retry).
type apiStatus interface {
	responseStatus() int
	responseMessage() string
}

func (r apiResponse[T]) responseStatus() int     { return r.Status }
func (r apiResponse[T]) responseMessage() string { return r.Msg }

// accountResult is the result of GET /account/info.
type accountResult struct {
	APIID    string `json:"apiid"`
	Email    string `json:"email"`
	SignupAt string `json:"signup_at"`
}

// listResult is the result of GET /file/listfolder.
type listResult struct {
	Folders []folderItem `json:"folders"`
	Files   []fileItem   `json:"files"`
}

type folderItem struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type fileItem struct {
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Link      string `json:"link"`
	CreatedAt int64  `json:"created_at"` // unix seconds
	Downloads int64  `json:"downloads"`
	LinkID    string `json:"linkid"`
	Convert   string `json:"convert"`
}

// ticketResult is the result of GET /file/dlticket.
type ticketResult struct {
	Ticket     string `json:"ticket"`
	WaitTime   int    `json:"wait_time"`
	ValidUntil string `json:"valid_until"`
}

// downloadResult is the result of GET /file/dl.
type downloadResult struct {
	Name string `json:"name"`
	Size int64  `json:"size"`
	URL  string `json:"url"`
}

// createFolderResult is the result of GET /file/createfolder.
type createFolderResult struct {
	FolderID string `json:"folderid"`
}

// uploadURLResult is the result of GET /file/ul: the short-lived upload URL the
// file must be POSTed to (multipart/form-data).
type uploadURLResult struct {
	URL        string `json:"url"`
	ValidUntil string `json:"valid_until"`
}

// uploadResult is the JSON returned by the upload server after a successful
// upload. Note that "size" is a string in the provider response.
type uploadResult struct {
	URL         string `json:"url"`
	SHA256      string `json:"sha256"`
	Name        string `json:"name"`
	Size        string `json:"size"`
	ContentType string `json:"content_type"`
	ID          string `json:"id"`
}
