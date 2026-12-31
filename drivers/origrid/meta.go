// Package origrid implements the Origrid driver.
//
// Provider API: https://origrid.io/api/v1, authenticated with an API key from
// the control panel ("API & Webhooks") sent as
// "Authorization: Bearer ogk_..." (the API accepts "X-API-Key: ogk_..." as
// well). The account is flat: GET /api/v1/files lists every file with its size,
// SHA-256, expiry and public page url ("/d/<id>"). There are no folders, so the
// storage root holds all files and sub-directories are empty.
//
// Downloads follow the same flow the RemoteUrlTreeCustom driver uses for
// origrid.io pages. The page code is the file id:
//
//  1. GET /d/<code>/__data.json carries a signed token in its SvelteKit data.
//     A browser User-Agent is required; anything else is answered with 403.
//  2. GET /dl/<token> answers 302 with a presigned Cloudflare R2 URL in
//     Location (X-Amz-SignedHeaders=host, X-Amz-Expires=21600), which is
//     range-capable and not IP-bound.
//
// The driver resolves both steps itself and hands the R2 URL to OpenList, which
// 302-redirects clients to it (see config.OnlyProxy).
//
// Writes: files are deleted with DELETE /api/v1/files/:id and uploaded through a
// presigned multipart session (POST /api/upload/create, then per part
// POST /api/upload/part for a signed PUT URL, then POST /api/upload/complete).
// The account is flat, so there is no mkdir/move/rename/copy.
package origrid

import (
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

const (
	// DefaultAPIBase is the public base URL of Origrid. It serves both the JSON
	// API (/api/v1/...) and the download page flow (/d/<code>, /dl/<token>), so
	// one base covers both. It is hardcoded (not a configurable addition field).
	DefaultAPIBase = "https://origrid.io"
	// linkTTL keeps a resolved R2 URL fresh, matching the RemoteUrlTreeCustom
	// driver: the page token is regenerated per request.
	linkTTL = 10 * time.Minute
	// resolveTimeout bounds one resolution step (the data fetch plus the
	// redirect lookup).
	resolveTimeout = 30 * time.Second
	// maxResolveBody caps how much of a resolution response body is read.
	maxResolveBody = 1 << 20 // 1 MiB
)

type Addition struct {
	// APIKey authenticates every API request through the
	// "Authorization: Bearer <key>" header.
	APIKey string `json:"api_key" required:"true" help:"Origrid API key (ogk_...), from the control panel under API & Webhooks."`
	// UploadConcurrency is the number of parts uploaded at a time. Each part in
	// flight is held in memory, and the server's part size is 64 MiB, so memory
	// use grows quickly with this value.
	UploadConcurrency int64 `json:"upload_concurrency" type:"number" default:"2" help:"Number of parts uploaded concurrently (each is held in memory; the server's part size is 64 MiB)."`
}

var config = driver.Config{
	Name:        "Origrid",
	LocalSort:   true,
	OnlyProxy:   false, // the resolved R2 URL can be 302-redirected to clients
	DefaultRoot: "/",
	CheckStatus: true,
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &Origrid{}
	})
}
