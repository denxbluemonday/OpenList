// Package udrop implements the UDrop driver.
//
// Provider API: https://www.udrop.com/api/v2/ (a YetiShare v2 API). Every
// endpoint is a POST; the driver first calls /authorize with the two account
// API keys to obtain an access_token + account_id, then reuses that token for
// the other requests (re-authorizing automatically once it expires).
//
// Downloads are served through a signed URL on the same host
// (https://www.udrop.com/<short>/<name>?download_token=...), which is
// range-capable, so the driver hands that URL to OpenList, which
// 302-redirects clients to it (see config.OnlyProxy).
package udrop

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

const (
	// DefaultAPIBase is the public base URL of the UDrop API. It is
	// hardcoded (not a configurable addition field).
	DefaultAPIBase = "https://www.udrop.com/api/v2"
)

type Addition struct {
	driver.RootID
	// Key1 and Key2 are the two account API keys (64 characters each) used by
	// POST /authorize.
	Key1 string `json:"key1" required:"true" help:"UDrop API key 1 (64 characters), from the account API page."`
	Key2 string `json:"key2" required:"true" help:"UDrop API key 2 (64 characters), from the account API page."`
}

var config = driver.Config{
	Name:        "Udrop",
	LocalSort:   true,
	OnlyProxy:   false, // UDrop serves a direct download URL that can be 302-redirected to clients
	DefaultRoot: "",
	CheckStatus: true,
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &Udrop{}
	})
}
