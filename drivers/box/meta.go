package box

import (
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

const (
	// Box always exposes the user's root folder with the id "0".
	defaultRootID = "0"
)

type Addition struct {
	RootFolderID string `json:"root_folder_id" default:"0" help:"Folder ID to expose as the root (leave empty or use 0 for the Box root folder)"`
	ClientID     string `json:"client_id" required:"true" help:"OAuth2 Client ID of your own Box app (Box Developer Console)"`
	ClientSecret string `json:"client_secret" help:"OAuth2 Client Secret of your own Box app (Box Developer Console)"`
	RefreshToken string `json:"refresh_token" required:"true" help:"OAuth2 refresh token obtained from the Box authorization flow"`
	AccessToken  string `json:"access_token" help:"Cached OAuth2 access token, filled automatically"`
	// UploadCutoff is the maximum size (in bytes) uploaded in a single request.
	// Larger files use a chunked upload session. Box requires the cutoff to be
	// at least 50 MiB.
	UploadCutoff int64 `json:"upload_cutoff" type:"number" default:"52428800" help:"Files larger than this size (in bytes) are uploaded with a chunked upload session (minimum 52428800)"`
}

// GetUploadCutoff returns the effective upload cutoff in bytes, falling back to
// the Box minimum when the configured value is not usable.
func (a Addition) GetUploadCutoff() int64 {
	if a.UploadCutoff >= minUploadCutoff {
		return a.UploadCutoff
	}
	return defaultUploadCutoff
}

// GetRootId returns the Box folder id that is exposed as the storage root.
func (a Addition) GetRootId() string {
	if id := strings.TrimSpace(a.RootFolderID); id != "" {
		return id
	}
	return defaultRootID
}

var _ driver.IRootId = Addition{}

var config = driver.Config{
	Name:        "Box",
	LocalSort:   true,
	OnlyProxy:   false,
	DefaultRoot: "0",
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &Box{}
	})
}
