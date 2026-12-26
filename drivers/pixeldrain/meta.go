// Package pixeldrain implements the Pixeldrain driver.
//
// Pixeldrain (https://pixeldrain.com) exposes a JSON API under
// https://pixeldrain.com/api. Authentication uses the account API key either as
// HTTP Basic (empty username + key) or as a bearer token.
//
// This driver targets the free-tier "file sharing" product, which is FLAT:
// there are no directories, the account is just a list of files. The paid
// "filesystem" (real directories under /filesystem/...) is intentionally not
// implemented.
//
// Downloads use the 302 method: https://pixeldrain.com/api/file/{id}?download
// is public and byte-range capable, so OpenList redirects the client straight to
// it and no API key is ever sent to the download endpoint (config.OnlyProxy is
// false).
//
// Writes: upload (PUT /file/{name}) and delete (DELETE /file/{id}) are
// supported. There is no file rename/move/copy endpoint, so MakeDir, Rename,
// Move and Copy return errs.NotImplement (Move/Copy then fall back to the
// framework's download+upload transfer).
package pixeldrain

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

const (
	// DefaultAPIBase is the Pixeldrain API base URL. It is hardcoded (not a
	// configurable addition field).
	DefaultAPIBase = "https://pixeldrain.com/api"
	// downloadBase serves the public, range-capable file download endpoint
	// (https://pixeldrain.com/api/file/{id}?download). No API key is used here.
	downloadBase = "https://pixeldrain.com"
)

type Addition struct {
	// APIKey is the Pixeldrain account API key, sent as HTTP Basic auth
	// (empty username) on every API call except the public download URL.
	APIKey string `json:"api_key" required:"true" help:"Pixeldrain API key from https://pixeldrain.com/user/api_keys."`
}

var config = driver.Config{
	Name:        "Pixeldrain",
	LocalSort:   true,
	OnlyProxy:   false, // public, range-capable download URL -> 302 to client
	NoUpload:    false, // upload supported via PUT /file/{name}
	DefaultRoot: "/",
	CheckStatus: true,
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &Pixeldrain{}
	})
}
