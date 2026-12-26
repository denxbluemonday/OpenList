package koofr

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

const defaultEndpoint = "https://app.koofr.net"

type Addition struct {
	driver.RootPath
	Endpoint string `json:"endpoint" required:"true" default:"https://app.koofr.net" help:"Koofr API endpoint, e.g. https://app.koofr.net"`
	Username string `json:"username" required:"true" help:"Koofr account email"`
	Password string `json:"password" required:"true" help:"App password generated at https://app.koofr.net/app/admin/preferences/password"`
	MountID  string `json:"mount_id" help:"Mount ID to use. If empty, the primary mount is used."`
	// SetModifiedTime mirrors rclone's setmtime option: some mounts (e.g. those
	// backed by Dropbox or Amazon Drive) do not support setting mtime, so it can
	// be turned off to avoid upload/copy failures.
	SetModifiedTime bool `json:"set_modified_time" type:"bool" default:"true" help:"Set the file modification time on upload and copy. Disable it for mounts backed by providers that do not support it (e.g. Dropbox, Amazon Drive)."`
}

var config = driver.Config{
	Name:        "Koofr",
	LocalSort:   true,
	OnlyProxy:   true,
	DefaultRoot: "/",
	CheckStatus: true,
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &Koofr{}
	})
}
