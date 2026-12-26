package proton_drive_v2

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

// Addition holds user-supplied configuration for a ProtonDrive V2 storage.
type Addition struct {
	driver.RootID

	// Proton account credentials.
	Email           string `json:"email" required:"true" type:"string" help:"Proton account email"`
	Password        string `json:"password" required:"true" type:"string" help:"Proton account password"`
	TwoFACode       string `json:"two_fa_code" type:"string" help:"TOTP 6-digit code; leave empty when the account has no 2FA"`
	MailboxPassword string `json:"mailbox_password" type:"string" help:"Mailbox password (only for accounts using two-password mode)"`

	RouterURL   string `json:"router_url" help:"Base URL of the Egress Node. Leave empty, or without hmac_secret, to stream files directly through OpenList"`
	HMACSecret  string `json:"hmac_secret" help:"Shared secret for HMAC-SHA256 stream signing; must equal the router's ROUTER_PROTON_HMAC_SECRET. Only used when router_url is set"`
	ProviderTag string `json:"provider_tag" default:"proton" help:"Provider identifier used by the Egress Node"`
	TokenTTL    int    `json:"token_ttl" type:"number" default:"3600" help:"Signed stream URL validity in seconds (0 = never expires)"`
}

var config = driver.Config{
	Name:        "ProtonDrive V2",
	LocalSort:   true,
	OnlyProxy:   false,
	DefaultRoot: "root",
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &ProtonDriveV2{}
	})
}
