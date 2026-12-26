// Package mocha implements the Mocha driver.
//
// Provider API: https://api.mocha.my, authenticated with an API key sent as an
// "Authorization: Bearer <key>" header. Files live at a path in the account;
// listings are path-based and paginated with a cursor. Downloads are served
// through a signed CDN URL (the API redirects to it), so the driver hands that
// URL to OpenList, which 302-redirects clients to it (see config.OnlyProxy).
package mocha

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

const (
	// DefaultAPIBase is the public base URL of the Mocha API. It is hardcoded
	// (not a configurable addition field).
	DefaultAPIBase = "https://api.mocha.my"
	// DefaultRootPath is the account path mapped to the storage root.
	DefaultRootPath = "/"
	// filesPageLimit is the page size requested while listing. The API clamps
	// it to 500 at most.
	filesPageLimit = 500
)

type Addition struct {
	driver.RootPath
	// APIKey authenticates every request through the
	// "Authorization: Bearer <key>" header.
	APIKey string `json:"api_key" required:"true" help:"Mocha API key (mocha_...), from the account API settings."`
}

var config = driver.Config{
	Name:        "Mocha",
	LocalSort:   true,
	OnlyProxy:   false, // Mocha returns a signed CDN link that can be 302-redirected to clients
	DefaultRoot: "/",
	CheckStatus: true,
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &Mocha{}
	})
}
