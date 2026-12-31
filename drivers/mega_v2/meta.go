package mega_v2

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

type Addition struct {
	// PublicLink runs the driver from a public MEGA share link without any
	// account. When set, Email/Password are not used and the storage is
	// read-only.
	PublicURL string `json:"public_url" required:"false" help:"Public MEGA link (https://mega.nz/folder/<handle>#<key> or https://mega.nz/file/<handle>#<key>). When set, the driver lists and streams the shared content without email/password (read-only)."`

	// Authentication credentials (required unless PublicURL is set)
	Email    string `json:"email" required:"false" help:"MEGA account email (required unless public_url is set)"`
	Password string `json:"password" required:"false" help:"MEGA account password (required unless public_url is set)"`

	// Optional 2FA
	TwoFACode   string `json:"two_fa_code" required:"false" help:"2FA 6-digit code, filling in the 2FA code alone will not support reloading driver"`
	TwoFASecret string `json:"two_fa_secret" required:"false" help:"2FA secret (base32)"`

	// Optional root folder (empty = root cloud drive)
	RootFolderID string `json:"root_folder_id" required:"false" help:"MEGA node hash for root folder (leave empty for Cloud Drive root; in public_url mode, an optional folder handle inside the shared tree)"`

	// Control Plane configuration. Both fields are optional: when router_url or
	// hmac_secret is missing the driver downloads and decrypts files itself
	// (native proxy) instead of handing out a signed Egress Node URL.
	RouterURL string `json:"router_url" help:"Base URL of Egress Node (e.g., https://router.example.com). Leave empty, or without hmac_secret, to stream files directly through OpenList"`

	// Security settings
	HMACSecret string `json:"hmac_secret" help:"Shared secret for HMAC-SHA256 signature (must match Egress Node config). Only used when router_url is set"`
	TokenTTL   int    `json:"token_ttl" type:"number" default:"3600" help:"Signed URL validity duration in seconds"`

	// Provider tag for multi-instance routing
	ProviderTag string `json:"provider_tag" default:"mega" help:"Provider identifier for Egress Node routing"`

	// Sessionless public-link mode
	PublicLinkMode bool `json:"public_link_mode" required:"false" default:"false" help:"Use public link handle (p) instead of MEGA session id (sid) in the stream URL (sessionless download). Only used when router_url and hmac_secret are set"`

	// Write behaviour
	MoveToTrash bool `json:"move_to_trash" default:"true" help:"Move deleted files/folders to the MEGA trash instead of deleting them permanently"`
}

var config = driver.Config{
	Name:      "MegaV2",
	LocalSort: true,
	OnlyProxy: false,
	// NoCache: false is default - allows HTTP 302 redirect or Down proxy URL
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &MegaV2{}
	})
}
