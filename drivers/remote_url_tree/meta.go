package remote_url_tree

import (
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
)

type Addition struct {
	RemoteURL string `json:"remote_url" type:"string" required:"true" help:"HTTP(S) URL of the remote text file that contains the url-tree structure (folder list / direct links)."`
	Headers   string `json:"headers" type:"text" help:"Optional custom HTTP headers sent when fetching RemoteURL, one 'Key: Value' per line (e.g. 'Authorization: Bearer xxx'). Lines starting with '#' are ignored."`
	CacheTTL  int    `json:"cache_ttl" type:"number" default:"300" help:"Cache TTL in seconds before refetching RemoteURL. Set to 0 to always refetch on every List."`
	HeadSize  bool   `json:"head_size" type:"bool" default:"false" help:"Use HTTP HEAD to get file size when the size in the structure is 0, but it may fail."`
}

// config intentionally mirrors url_tree: OnlyIndices keeps it a link-index
// driver, while leaving OnlyProxy/NoLinkURL unset so the standard Web Proxy,
// 302 redirect and Download Proxy URL (down_proxy_url) options stay available.
var config = driver.Config{
	Name:        "RemoteUrlTree",
	LocalSort:   true,
	NoCache:     true,
	CheckStatus: true,
	OnlyIndices: true,
}

func (Addition) GetRootPath() string {
	return "/"
}

func init() {
	op.RegisterDriver(func() driver.Driver {
		return &RemoteUrlTree{}
	})
}
