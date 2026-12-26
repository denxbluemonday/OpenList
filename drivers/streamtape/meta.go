// Package streamtape implements the Streamtape driver.
//
// Provider API: https://api.streamtape.com (all endpoints are HTTP GET and use
// the "login" + "key" query parameters for authentication). Every response is
// an envelope of the form {"status":<int>,"msg":"...","result":<...>} and the
// HTTP status stays 200 even for API-level errors, so the envelope's status
// field (not the HTTP status) decides success.
//
// Downloads are IP-bound: a download URL is only valid from the IP that
// requested it, and Streamtape has no 302-redirect friendly direct link. The
// driver therefore sets OnlyProxy, so OpenList's native proxy resolves the
// ticket + link and streams the file itself (the CDN URL is never handed to the
// client).
package streamtape

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

const (
	// DefaultAPIBase is the public base URL of the Streamtape API. It is
	// hardcoded (not a configurable addition field).
	DefaultAPIBase = "https://api.streamtape.com"
	// DefaultUserAgent is sent for every API request. Streamtape sits behind a
	// CDN; a browser-like User-Agent is the safest default.
	DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
)

type Addition struct {
	// Login is the account API login (a 20-character hex string), shown next to
	// the API key in the User Panel's "Account Settings" tab.
	Login string `json:"api_login" required:"true" help:"Streamtape API login (User Panel -> Account Settings -> API)."`
	// APIKey is the account API key / API password, sent as the "key" query
	// parameter.
	APIKey string `json:"api_key" required:"true" help:"Streamtape API key (User Panel -> Account Settings -> API)."`
}

var config = driver.Config{
	Name:        "Streamtape",
	LocalSort:   true,
	OnlyProxy:   true, // download URLs are IP-bound and must not be 302-redirected
	DefaultRoot: "",
	CheckStatus: true,
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &Streamtape{}
	})
}
