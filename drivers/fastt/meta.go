// Package fastt implements the Fastt driver.
//
// Fastt (https://fastt.gg) is a file host with a small JSON API keyed by a
// personal API key ("fst_...") sent as "Authorization: Bearer <key>". The
// public API can list the account's files and folders, delete a file and start
// an upload, but it exposes NO download endpoint and NO mkdir/move/rename/copy
// endpoints.
//
// Downloads are resolved by scraping the public file page
// "https://fastt.gg/f/<code>". Its server-rendered Inertia payload
// (<script data-page="app" type="application/json">) carries, for media files,
// a direct "streamUrl" on "https://s1.fastt.gg/d/<token>/<name>". Files without
// one (non-media) are resolved through the page's "POST /f/<code>/download"
// route, which needs the page's CSRF cookie, accepts an empty Turnstile token
// and is gated by a short countdown. Both yield a direct, range-capable URL, so
// it can be 302-redirected to clients (config.OnlyProxy is false).
//
// Write operations use a mix of the JSON API and the website's session routes:
//   - upload   : POST /api/v1/uploads + tus (API key)
//   - remove   : DELETE /api/v1/files/<code> (file, API key) or the website
//     "POST /files/delete" (folder)
//   - mkdir    : website "POST /folders"
//   - move     : website "POST /files/move"
//   - rename   : website "PATCH /files/<id>" or "PATCH /folders/<id>"
//   - copy     : none -> errs.NotImplement (framework download+upload fallback)
//
// The website routes need a logged-in session, so "username" (email) and
// "password" are required for mkdir/move/rename and for deleting folders. They
// operate on the file's numeric database id, which is looked up through the
// dashboard's search ("GET /files?q=<name>").
package fastt

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

const (
	// DefaultBase is the main site, used for the JSON API and the file pages.
	DefaultBase = "https://fastt.gg"
	// APIBase is the versioned JSON API base.
	APIBase = DefaultBase + "/api/v1"
	// filesPerPage is the page size requested while listing. The API clamps
	// per_page to 1..100.
	filesPerPage = 100
)

type Addition struct {
	// APIKey is the account API key (fst_...), sent as a Bearer token.
	APIKey string `json:"api_key" required:"true" help:"Fastt API key (fst_...), from the account API page."`
	// Username is the account email, needed for the website session routes
	// (mkdir, move, rename, delete folder).
	Username string `json:"username" help:"Fastt account email. Required for mkdir/move/rename and deleting folders (website session routes)."`
	// Password is the account password, used only to log in for those routes.
	Password string `json:"password" help:"Fastt account password. Required for mkdir/move/rename and deleting folders."`
}

var config = driver.Config{
	Name:        "Fastt",
	LocalSort:   true,
	OnlyProxy:   false, // Fastt serves a direct, range-capable download URL
	DefaultRoot: "",
	CheckStatus: true,
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &Fastt{}
	})
}
