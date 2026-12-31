package origrid

import (
	"fmt"
	"strings"
)

// apiError is a non-2xx API response. The API answers {"message": "...",
// "code": "..."} - e.g. {"message":"Invalid API key."} with 401, or
// {"message":"Invalid upload request.","code":"bad_request"} with 400.
type apiError struct {
	StatusCode int    `json:"-"`
	Status     string `json:"-"`
	Message    string `json:"message"`
	Code       string `json:"code"`
}

func (e *apiError) Error() string {
	out := fmt.Sprintf("Origrid: HTTP %d (%s)", e.StatusCode, e.Status)
	if e.Message != "" {
		out += ": " + e.Message
	}
	if e.Code != "" {
		out += " (" + e.Code + ")"
	}
	return out
}

// fileItem is one file of the account, as returned by GET /api/v1/files and
// GET /api/v1/files/:id.
//
// Status is "active" for a live file. URL is the public page path
// ("/d/<code>") whose code is the download page code; the API returns the file
// id there, but the code is read from URL when it is present.
type fileItem struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Size      int64  `json:"size"`
	Downloads int64  `json:"downloads"`
	Status    string `json:"status"`
	SHA256    string `json:"sha256"`
	URL       string `json:"url"`
	ExpiresAt string `json:"expiresAt"`
	CreatedAt string `json:"createdAt"`
}

// listResp is the response of GET /api/v1/files. The API pages nothing: the
// whole account is returned in one response.
type listResp struct {
	Files []fileItem `json:"files"`
}

// errMessage returns the message of an apiError when err is one.
func apiErrorMessage(err error) string {
	if apiErr, ok := err.(*apiError); ok {
		return strings.TrimSpace(apiErr.Message)
	}
	return ""
}

// deleteResp is the response of DELETE /api/v1/files/:id: {"deleted":true}.
type deleteResp struct {
	Deleted bool `json:"deleted"`
}

// uploadCreateResp is the response of POST /api/upload/create: a presigned
// multipart session. PartSize is chosen by the server (64 MiB at the time of
// writing); ClaimToken is null for an API-key upload.
type uploadCreateResp struct {
	FileID     string  `json:"fileId"`
	Key        string  `json:"key"`
	UploadID   string  `json:"uploadId"`
	PartSize   int64   `json:"partSize"`
	ClaimToken *string `json:"claimToken"`
}

// uploadPartResp is the response of POST /api/upload/part: the signed URL the
// part bytes are PUT to.
type uploadPartResp struct {
	URL string `json:"url"`
}

// uploadedPart is one entry of the "parts" array sent to
// POST /api/upload/complete. The ETag is the one the storage answered for the
// PUT, without its quotes.
type uploadedPart struct {
	PartNumber int    `json:"partNumber"`
	ETag       string `json:"etag"`
}

// uploadCompleteResp is the response of POST /api/upload/complete. Status is
// "processing" right after the upload and turns into "active" once the server
// has hashed and registered the file.
type uploadCompleteResp struct {
	ID     string `json:"id"`
	Status string `json:"status"`
	URL    string `json:"url"`
}
