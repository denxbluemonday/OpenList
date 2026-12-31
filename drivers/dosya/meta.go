// Package dosya implements the Dosya driver.
//
// Provider API: https://api.dosya.dev, authenticated with an API key from
// https://dosya.dev/profile ("API keys") sent as an
// "Authorization: Bearer <key>" header. Files live inside a workspace; a key
// restricted to a single workspace may leave workspace_id blank, and the driver
// resolves it from GET /api/workspaces.
//
// Folders ("fld_...") and files ("fil_...") are addressed by id, so objects are
// identified by their provider id and listings are paginated
// (GET /api/files?workspace_id=&folder_id=&page=&per_page=).
//
// Downloads use the 302 method: GET /api/files/:id/download answers 302 with a
// presigned storage URL in Location. That URL carries its own credentials and
// rejects a request that also has a bearer token, so the driver resolves the
// redirect itself and hands the URL to OpenList, which 302-redirects clients to
// it (see config.OnlyProxy).
//
// Writes: mkdir, rename, move, copy (files only - the provider has no folder
// copy endpoint), delete (permanent) and upload. A small file goes up in one
// PUT; a bigger one is uploaded multipart with the layout the server picks at
// init, part 1 first and the rest concurrently.
package dosya

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

const (
	// DefaultAPIBase is the public base URL of the Dosya API. It is hardcoded
	// (not a configurable addition field).
	DefaultAPIBase = "https://api.dosya.dev"
	// listPageSize is the page size requested while listing. The server clamps
	// it and may answer with a smaller per_page, so pagination is driven by
	// pagination.total_pages rather than by this value.
	listPageSize = 500
	// maxListPages bounds the number of pages fetched for one directory.
	maxListPages = 1000
)

type Addition struct {
	driver.RootID
	// APIKey authenticates every request through the
	// "Authorization: Bearer <key>" header.
	APIKey string `json:"api_key" required:"true" help:"Dosya API key (dos_...), from https://dosya.dev/profile under \"API keys\"."`
	// WorkspaceID selects the workspace. Leave it blank when the API key can
	// reach a single workspace: the driver then fills it in from
	// GET /api/workspaces.
	WorkspaceID string `json:"workspace_id" help:"Dosya workspace ID. Leave blank when the API key can only reach one workspace (auto-detected)."`
	// UploadConcurrency is the number of parts of one file uploaded at a time.
	// Each part in flight is held in memory, so memory use grows with this
	// value times the part size the server picks (10 MiB).
	UploadConcurrency int64 `json:"upload_concurrency" type:"number" default:"4" help:"Number of parts uploaded concurrently for a multipart upload (each is held in memory)."`
}

var config = driver.Config{
	Name:        "Dosya",
	LocalSort:   true,
	OnlyProxy:   false, // the download endpoint redirects to a signed URL that can be 302-redirected to clients
	DefaultRoot: "",
	CheckStatus: true,
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &Dosya{}
	})
}
