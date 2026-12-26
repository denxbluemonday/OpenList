package mega_v2

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

type Addition struct {
	// Authentication credentials
	Email    string `json:"email" required:"true" help:"MEGA account email"`
	Password string `json:"password" required:"true" help:"MEGA account password"`

	// Optional 2FA
	TwoFACode   string `json:"two_fa_code" required:"false" help:"2FA 6-digit code, filling in the 2FA code alone will not support reloading driver"`
	TwoFASecret string `json:"two_fa_secret" required:"false" help:"2FA secret (base32)"`

	// Optional root folder (empty = root cloud drive)
	RootFolderID string `json:"root_folder_id" required:"false" help:"MEGA node hash for root folder (leave empty for Cloud Drive root)"`

	RouterURL string `json:"router_url" help:"Base URL of Egress Node. Leave empty, or without hmac_secret, to stream files directly through OpenList"`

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
