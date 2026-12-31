package filester

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

const (
	// DefaultAPIBase is the Filester REST API base URL.
	DefaultAPIBase = "https://u1.filester.me"
	// DownloadEndpoint mints a short-lived CDN URL for a file slug. It lives on
	// the main domain (not the u1 API host) and does not require authentication.
	DownloadEndpoint = "https://filester.me/v2/api/public/download"
	// RootFolderID is the sentinel Filester uses for the account root.
	RootFolderID = "root"
	// DefaultUserAgent is sent for every API request.
	DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

type Addition struct {
	driver.RootID
	// APIKey is sent as an "Authorization: Bearer <key>" header.
	APIKey string `json:"api_key" required:"true" help:"Filester API key (Account Settings -> API). Sent as an Authorization: Bearer header."`
	// APIBase keeps the API host configurable.
	APIBase string `json:"api_base" default:"https://u1.filester.me" help:"Filester API base URL."`
	// UserAgent overrides the default request User-Agent.
	UserAgent string `json:"user_agent" default:"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36" help:"User-Agent used for Filester API requests."`
}

var config = driver.Config{
	Name:        "Filester",
	LocalSort:   true,
	OnlyProxy:   false, // Filester supports 302 redirects to its CDN
	DefaultRoot: "root",
	CheckStatus: true,
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &Filester{}
	})
}
