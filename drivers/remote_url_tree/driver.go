package remote_url_tree

import (
	"context"
	stdpath "path"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/url_tree"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	log "github.com/sirupsen/logrus"
)

// RemoteUrlTree mounts a url-tree structure (same syntax as the built-in
// UrlTree driver) whose text content is fetched over HTTP GET from a
// configurable RemoteURL, with TTL based caching and force refresh on Init.
type RemoteUrlTree struct {
	model.Storage
	Addition
	mu        sync.RWMutex
	root      *url_tree.Node
	lastFetch time.Time
}

func (d *RemoteUrlTree) Config() driver.Config {
	return config
}

func (d *RemoteUrlTree) GetAddition() driver.Additional {
	return &d.Addition
}

// Init always forces a fresh fetch from RemoteURL. It is called on storage
// create/update (Save button / /api/admin/storage/update), so the newest remote
// structure is loaded immediately without waiting for CacheTTL to expire.
// If the fetch fails and no previous cache exists, a descriptive error is
// returned so the storage status is set to error.
func (d *RemoteUrlTree) Init(ctx context.Context) error {
	return d.refresh(ctx, true)
}

func (d *RemoteUrlTree) Drop(ctx context.Context) error {
	return nil
}

func (d *RemoteUrlTree) Get(ctx context.Context, path string) (model.Obj, error) {
	if err := d.refresh(ctx, false); err != nil {
		return nil, err
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	node := url_tree.GetNodeFromRootByPath(d.root, path)
	return nodeToObj(node, path)
}

func (d *RemoteUrlTree) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	if err := d.refresh(ctx, false); err != nil {
		return nil, err
	}
	d.mu.RLock()
	defer d.mu.RUnlock()
	node := url_tree.GetNodeFromRootByPath(d.root, dir.GetPath())
	log.Debugf("remote_url_tree: path: %s, node: %+v", dir.GetPath(), node)
	if node == nil {
		return nil, errs.ObjectNotFound
	}
	if isFile(node) {
		return nil, errs.NotFolder
	}
	return utils.SliceConvert(node.Children, func(node *url_tree.Node) (model.Obj, error) {
		return nodeToObj(node, stdpath.Join(dir.GetPath(), node.Name))
	})
}

// Link returns the stored direct URL. OpenList then decides how to serve it:
// 302 redirect (web_proxy off), native proxy, or the external Download Proxy
// URL (down_proxy_url), fully compatible with the Web Proxy & Download Proxy
// URL features.
func (d *RemoteUrlTree) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	node := url_tree.GetNodeFromRootByPath(d.root, file.GetPath())
	log.Debugf("remote_url_tree: path: %s, node: %+v", file.GetPath(), node)
	if node == nil {
		return nil, errs.ObjectNotFound
	}
	if !isFile(node) {
		return nil, errs.NotFile
	}
	return &model.Link{
		URL: node.Url,
	}, nil
}

// --- Read-only driver: all write operations are not implemented ---

func (d *RemoteUrlTree) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *RemoteUrlTree) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *RemoteUrlTree) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *RemoteUrlTree) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	return nil, errs.NotImplement
}

func (d *RemoteUrlTree) Remove(ctx context.Context, obj model.Obj) error {
	return errs.NotImplement
}

func (d *RemoteUrlTree) Put(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress) error {
	return errs.NotImplement
}

var _ driver.Driver = (*RemoteUrlTree)(nil)
