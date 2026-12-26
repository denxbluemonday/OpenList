package datavaults

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

const (
	// DefaultAPIBase is the public base URL of the DataVaults API. It is
	// hardcoded (no longer a configurable addition field).
	DefaultAPIBase = "https://datavaults.co/api"
	// DefaultOrigin and DefaultReferer mirror the DataVaults website. They are
	// sent with every API request, and handed to the external download proxy
	// (down_proxy_url) alongside the IP-bound /file/direct_link request, exactly
	// like the pCloud V2 driver.
	DefaultOrigin  = "https://datavaults.co"
	DefaultReferer = "https://datavaults.co/"
	// DefaultUserAgent is sent for every API request. DataVaults is a
	// file-sharing host that sits behind a CDN, a browser-like User-Agent is
	// the safest default.
	DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

type Addition struct {
	driver.RootID
	// APIKey authenticates every request through the "key" query parameter.
	APIKey string `json:"api_key" required:"true" help:"DataVaults API key, available at https://datavaults.co/?op=my_account (API Keys section)."`
	// UserAgent overrides the default request User-Agent.
	UserAgent string `json:"user_agent" default:"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36" help:"User-Agent used for DataVaults API requests."`
}

var config = driver.Config{
	Name:        "DataVaults",
	LocalSort:   true,
	OnlyProxy:   true, // DataVaults serves a tokenised CDN link that must not be 302-redirected to clients
	DefaultRoot: "0",
	CheckStatus: true,
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &DataVaults{}
	})
}
