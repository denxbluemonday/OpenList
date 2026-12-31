package cryptfiles

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"sync"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/go-resty/resty/v2"
	log "github.com/sirupsen/logrus"
)

type CryptFiles struct {
	model.Storage
	Addition

	mu        sync.RWMutex
	umk       []byte                  // unlocked user master key
	folders   map[string]*apiFolder   // flat folder tree (id -> folder)
	fragments map[string]fragmentMeta // file id -> decrypted fragment
	rootFID   string                  // resolved root folder id
	client    *resty.Client           // HTTP client (resty-level retry disabled)
}

func (d *CryptFiles) Config() driver.Config {
	cfg := config
	// Force proxying only when there is no Egress Node to hand the stream to.
	// Keep the flags off while the storage is still unconfigured (api_token
	// empty) so the driver registration form stays stable.
	if strings.TrimSpace(d.APIToken) != "" && !d.routerConfigured() {
		cfg.OnlyProxy = true
		cfg.NoLinkURL = true
	}
	return cfg
}

func (d *CryptFiles) GetAddition() driver.Additional {
	return &d.Addition
}

func (d *CryptFiles) Init(ctx context.Context) error {
	if strings.TrimSpace(d.APIToken) == "" {
		return fmt.Errorf("cryptfiles: api_token is required")
	}
	if strings.TrimSpace(d.AccountPassword) == "" {
		return fmt.Errorf("cryptfiles: account_password is required")
	}
	d.APIBaseURL = d.apiBase()
	d.UserAgent = d.userAgent()

	// Validate the token and its scopes.
	var acct accountResp
	if _, err := d.request(ctx, http.MethodGet, "/account", func(r *resty.Request) {
		r.SetResult(&acct)
	}); err != nil {
		return err
	}
	if !acct.Success {
		return fmt.Errorf("cryptfiles: /account failed: %s", strings.TrimSpace(acct.Message))
	}

	// Unlock the master key with the account password.
	if err := d.loadMasterKey(ctx); err != nil {
		return err
	}

	// Resolve the root and cache the folder tree.
	d.rootFID = d.GetRootId()
	return d.loadFolders(ctx)
}

func (d *CryptFiles) Drop(ctx context.Context) error {
	d.mu.Lock()
	d.umk = nil
	d.folders = nil
	d.fragments = nil
	d.mu.Unlock()
	return nil
}

func (d *CryptFiles) GetRoot(ctx context.Context) (model.Obj, error) {
	id := d.rootFID
	if strings.TrimSpace(id) == "" {
		id = rootID
	}
	obj := &model.Object{ID: id, Path: "/", Name: "root", IsFolder: true}
	if f := d.folderByID(id); f != nil {
		obj.Modified = parseAPITime(f.UpdatedAt)
	}
	return obj, nil
}

func (d *CryptFiles) folderByID(id string) *apiFolder {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.folders[id]
}

func (d *CryptFiles) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	folderID := d.rootFID
	if strings.TrimSpace(folderID) == "" {
		folderID = rootID
	}
	parentPath := "/"
	if dir != nil {
		if id := strings.TrimSpace(dir.GetID()); id != "" {
			folderID = id
		}
		parentPath = dir.GetPath()
	}

	// Refresh the folder tree so renames/moves show up.
	if err := d.loadFolders(ctx); err != nil {
		return nil, err
	}

	d.mu.RLock()
	folders := make([]apiFolder, 0, len(d.folders))
	for _, f := range d.folders {
		folders = append(folders, *f)
	}
	d.mu.RUnlock()

	objs := make([]model.Obj, 0, len(folders))
	for i := range folders {
		if folderParentKey(&folders[i]) == folderID {
			objs = append(objs, d.folderToObj(&folders[i], parentPath))
		}
	}

	entries, err := d.listFileKeys(ctx, folderID)
	if err != nil {
		return nil, err
	}
	for _, e := range entries {
		if e.FileStatus != "" && e.FileStatus != "available" {
			continue
		}
		if e.Owned != nil && !*e.Owned {
			continue
		}
		meta, err := d.rememberFragment(e)
		if err != nil {
			log.Warnf("cryptfiles: skip file %s: %v", e.FileID, err)
			continue
		}
		objs = append(objs, d.fileToObj(e, meta, parentPath))
	}
	return objs, nil
}

var _ driver.Driver = (*CryptFiles)(nil)
