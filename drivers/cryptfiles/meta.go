package cryptfiles

import (
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

const (
	// rootID is the sentinel id for the account root (files/folders there have
	// a null parent/folder id).
	rootID = "root"

	defaultAPIBase = "https://cryptfiles.cloud/api/public/v1"

	// defaultUserAgent is a browser-like agent: cryptfiles.cloud sits behind
	// Cloudflare, which rejects unusual agents.
	defaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36"
)

type Addition struct {
	APIBaseURL      string `json:"api_base_url" default:"https://cryptfiles.cloud/api/public/v1" help:"cryptfiles.cloud Public API base URL"`
	APIToken        string `json:"api_token" required:"true" help:"Public API token (cfpat_...). Read scopes: account:read, files:read, files:download, folders:read. Add files:upload, files:write and folders:write to enable upload, rename, move and delete (uploads require a verified email)"`
	AccountPassword string `json:"account_password" required:"true" help:"Your cryptfiles account password (it is also the master password). Used locally to unwrap the master key and decrypt file names/keys; it is never sent to cryptfiles.cloud"`
	RootFolderID    string `json:"root_folder_id" help:"Folder ID to expose as the root (leave empty for the account root)"`
	UserAgent       string `json:"user_agent" default:"Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36" help:"User-Agent used for API requests (Cloudflare may reject unusual agents)"`

	// Egress Node (optional). When router_url and hmac_secret are set, Link
	// returns a signed stream URL and the router nodes fetch/decrypt the
	// ciphertext; otherwise OpenList decrypts in-process (native proxy).
	RouterURL   string `json:"router_url" help:"Base URL of the OpenList Egress Node, e.g. https://router.example.com (no trailing slash). Leave empty, or without hmac_secret, to stream through OpenList"`
	HMACSecret  string `json:"hmac_secret" help:"Shared secret for HMAC-SHA256 stream signing; must equal the router's ROUTER_CRYPTFILES_HMAC_SECRET. Only used when router_url is set"`
	ProviderTag string `json:"provider_tag" default:"cryptfiles" help:"Provider identifier used by the Egress Node (keep it as \"cryptfiles\"). Only used in Egress Node mode"`
	TokenTTL    int    `json:"token_ttl" type:"number" default:"3600" help:"Signed stream URL validity in seconds (0 = never expires). Only used in Egress Node mode"`
}

// GetRootId returns the folder id that is exposed as the storage root.
func (a Addition) GetRootId() string {
	if id := strings.TrimSpace(a.RootFolderID); id != "" {
		return id
	}
	return rootID
}

var _ driver.IRootId = Addition{}

var config = driver.Config{
	Name:        "CryptFiles",
	LocalSort:   true, // names are only known locally, so sorting happens locally
	CheckStatus: true,
	DefaultRoot: rootID,
	// OnlyProxy/NoLinkURL are set dynamically by Config(): proxying is forced
	// only when no Egress Node is configured.
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &CryptFiles{}
	})
}
