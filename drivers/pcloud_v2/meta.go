package pcloud_v2

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

const (
	APIRegionUS = "us"
	APIRegionEU = "eu"

	DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36"
)

type Addition struct {
	AccessToken string `json:"access_token" help:"OAuth2 access token from the pCloud app authorization flow. pCloud issues long-lived tokens and no refresh token."`
	// AuthCode is the legacy browser auth token. It is only used when
	// access_token is empty, so existing storages keep working.
	AuthCode     string `json:"auth_code" help:"Legacy pCloud browser auth token. Used only when access_token is empty."`
	RootFolderID string `json:"root_folder_id" default:"0" help:"Folder ID to expose as the root (leave empty or use 0 for pCloud root)"`
	APIRegion    string `json:"api_region" type:"select" options:"us,eu" default:"us" help:"Region of the pCloud account: us or eu"`
	UserAgent    string `json:"user_agent" default:"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36" help:"User-Agent used for pCloud API requests"`
}

func (a Addition) GetRootId() string {
	return a.RootFolderID
}

var _ driver.IRootId = Addition{}

var config = driver.Config{
	Name:        "pCloud V2",
	LocalSort:   false,
	OnlyProxy:   true,
	DefaultRoot: "0",
	CheckStatus: true,
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &PCloudV2{}
	})
}
