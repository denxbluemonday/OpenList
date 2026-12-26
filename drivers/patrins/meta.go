// Package patrins implements the Patrins driver.
//
// Provider API: https://patrins.com/api (documented at https://developer.patrins.com).
// Authentication uses a bearer token ("Authorization: Bearer <token>"): either a
// long-lived API key (patrins_...) or an OAuth access token (pat_...).
//
// Listing is id-based: folders come from GET /api/folders?parentId=<id> and files
// from GET /api/files/folder/<id> (omit the id for the account root). A download
// link is issued by POST /api/download/<id>/token, which requires the request to
// carry a "Referer" header pointing at the file page; the response holds a direct
// "https://dl.patrins.com/dl/<hash>" URL (valid for 12 hours) that supports HTTP
// Range, so OpenList can 302-redirect clients to it (see config.OnlyProxy).
package patrins

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

const (
	// DefaultAPIBase is the public base URL of the Patrins API. It is hardcoded
	// (not a configurable addition field).
	DefaultAPIBase = "https://patrins.com"
	// filesPageLimit is the page size requested while listing files.
	filesPageLimit = 100
	// rootID is the sentinel object id used for the storage root.
	rootID = "root"
)

type Addition struct {
	// APIKey authenticates every request through the
	// "Authorization: Bearer <key>" header.
	APIKey string `json:"api_key" required:"true" help:"Patrins API key (patrins_...), from https://developer.patrins.com (API Keys)."`
	// OAuthToken is an optional OAuth access token; when set it is used instead of
	// the API key.
	OAuthToken string `json:"oauth_token" help:"Optional Patrins OAuth access token (pat_...); used instead of the API key when set."`
}

var config = driver.Config{
	Name:        "Patrins",
	LocalSort:   true,
	OnlyProxy:   false, // Patrins returns a direct dl.patrins.com link that can be 302-redirected to clients
	DefaultRoot: "/",
	CheckStatus: true,
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &Patrins{}
	})
}
