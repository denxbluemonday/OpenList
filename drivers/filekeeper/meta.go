package filekeeper

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

const (
	// DefaultAPIBase is the public base URL of the FileKeeper API.
	DefaultAPIBase = "https://filekeeper.net/api"
	// DefaultUserAgent is sent for every API request.
	DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

type Addition struct {
	driver.RootID
	// APIKey authenticates every request through the "key" query parameter.
	APIKey string `json:"api_key" required:"true" help:"FileKeeper API key, available at https://filekeeper.net/?op=my_account (API Keys section)."`
	// APIBase keeps the endpoint configurable in case FileKeeper moves it.
	APIBase string `json:"api_base" default:"https://filekeeper.net/api" help:"FileKeeper API base URL."`
	// UserAgent overrides the default request User-Agent.
	UserAgent string `json:"user_agent" default:"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36" help:"User-Agent used for FileKeeper API requests."`
}

var config = driver.Config{
	Name:        "FileKeeper",
	LocalSort:   true,
	OnlyProxy:   false, // FileKeeper returns a direct CDN link that can be 302-redirected to clients
	DefaultRoot: "0",
	CheckStatus: true,
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &FileKeeper{}
	})
}
