package icedrive

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

const DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/158.0.0.0 Safari/537.36"

type Addition struct {
	Token        string `json:"token" required:"true" secret:"true" help:"Bearer token from Icedrive browser session"`
	UserAgent    string `json:"user_agent" required:"true" help:"Browser User-Agent; Icedrive API returns 404 without it"`
	RootFolderID string `json:"root_folder_id" default:"0" help:"Folder ID to expose as the root (leave empty or use 0 for Icedrive root; numeric IDs and folder-<id> are accepted)"`
}

func (a Addition) GetRootId() string {
	id, err := normalizeRootFolderID(a.RootFolderID)
	if err != nil {
		return RootID
	}
	return id
}

var _ driver.IRootId = Addition{}

var config = driver.Config{
	Name:        "Icedrive",
	LocalSort:   false,
	DefaultRoot: "0",
	CheckStatus: true,
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &Icedrive{}
	})
}
