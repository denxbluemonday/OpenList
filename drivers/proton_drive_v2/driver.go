package proton_drive_v2

import (
	"context"
	"encoding/hex"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/ProtonMail/gopenpgp/v2/crypto"
	"github.com/henrybear327/go-proton-api"
	log "github.com/sirupsen/logrus"
)

const (
	// apiAppVersion is sent as the x-pm-appversion header. Proton gates the API
	// by client platform: unknown or outdated clients are rejected at login
	// ("Code 5003") and, more importantly, block uploads are refused with
	// "Code 2000 / outdated version of the app" unless the request comes from a
	// platform Proton recognises.
	//
	// Proton blesses rclone as an official external client via the
	// "external-drive-rclone" platform, so we announce ourselves as such. The
	// version tracks rclone's release; bump it if Proton starts rejecting it.
	apiAppVersion = "external-drive-rclone@1.76.0-stable"
	// apiUserAgent is the User-Agent used for every Proton API call.
	apiUserAgent = "rclone/v1.76.0"
	// rootFolderAlias is the placeholder root id handled specially in Init.
	rootFolderAlias = "root"
)

// ProtonDriveV2 is the OpenList Proton Drive (E2EE) driver.
type ProtonDriveV2 struct {
	model.Storage
	Addition

	mu sync.RWMutex

	// sizeCache memetakan linkID -> ukuran plaintext (ukuran terenkripsi Proton
	// pada Link.Size TIDAK boleh dipakai sebagai ukuran unduh).
	sizeCache sync.Map

	manager *proton.Manager
	client  *proton.Client

	userKR   *crypto.KeyRing
	addrKRs  map[string]*crypto.KeyRing
	addrData map[string]proton.Address

	mainShare     *proton.Share
	mainShareKR   *crypto.KeyRing
	defaultAddrKR *crypto.KeyRing
	// defaultAddrEmail is the email address that owns defaultAddrKR; it is the
	// signature address for everything we create.
	defaultAddrEmail string

	// writeMu serialises write operations (mkdir/move/rename/trash/upload). It
	// is deliberately separate from mu so writes never block reads/downloads.
	writeMu sync.Mutex

	// apiMu guards the ids used by the HTTP transport to upgrade deprecated
	// drive endpoints to their drive/v2 equivalents.
	apiMu       sync.RWMutex
	apiShareID  string
	apiVolumeID string
}

// Config returns the driver configuration.
func (d *ProtonDriveV2) Config() driver.Config {
	cfg := config
	// Email is empty while the driver info is registered.
	if d.Email != "" && !d.routerConfigured() {
		cfg.OnlyProxy = true
		cfg.NoLinkURL = true
	}
	return cfg
}

func (d *ProtonDriveV2) GetAddition() driver.Additional { return &d.Addition }

// Init logs in to Proton with the configured credentials, unlocks the account
// key hierarchy, and resolves the active volume's main share (the root of the
// file tree).
func (d *ProtonDriveV2) Init(ctx context.Context) error {
	if d.Email == "" {
		return fmt.Errorf("email is required")
	}
	if d.Password == "" {
		return fmt.Errorf("password is required")
	}

	d.mu.Lock()
	defer d.mu.Unlock()

	manager := proton.New(
		proton.WithAppVersion(apiAppVersion),
		proton.WithUserAgent(apiUserAgent),
		proton.WithTransport(&driveAPITransport{base: http.DefaultTransport, d: d}),
	)

	client, auth, err := manager.NewClientWithLogin(ctx, d.Email, []byte(d.Password))
	if err != nil {
		return fmt.Errorf("proton login failed: %w", err)
	}

	if auth.TwoFA.Enabled&proton.HasTOTP != 0 {
		if d.TwoFACode == "" {
			return fmt.Errorf("the account requires 2FA, but no two_fa_code was provided")
		}
		if err := client.Auth2FA(ctx, proton.Auth2FAReq{TwoFactorCode: d.TwoFACode}); err != nil {
			return fmt.Errorf("proton 2FA verification failed: %w", err)
		}
	}

	// The passphrase that unlocks the user keys is the account password, unless
	// the account uses two-password mode (then it is the mailbox password).
	keyPass := []byte(d.Password)
	if auth.PasswordMode == proton.TwoPasswordMode {
		if d.MailboxPassword == "" {
			return fmt.Errorf("the account uses two-password mode, but no mailbox_password was provided")
		}
		keyPass = []byte(d.MailboxPassword)
	}

	userKR, addrKRs, addrData, _, err := unlockAccount(ctx, client, keyPass, nil)
	if err != nil {
		return fmt.Errorf("failed to unlock Proton account keys: %w", err)
	}

	mainShare, err := resolveMainShare(ctx, client)
	if err != nil {
		return err
	}

	mainShareAddrKR, ok := addrKRs[mainShare.AddressID]
	if !ok || mainShareAddrKR == nil {
		return fmt.Errorf("no address keyring found for the main share address %q", mainShare.AddressID)
	}

	mainShareKR, err := mainShare.GetKeyRing(mainShareAddrKR)
	if err != nil {
		return fmt.Errorf("failed to unlock the main share keyring: %w", err)
	}

	// Resolve the exposed root: an empty/"root" value means the account root.
	if d.RootFolderID == "" || d.RootFolderID == rootFolderAlias {
		d.RootFolderID = mainShare.LinkID
	}

	defaultAddrEmail := mainShare.Creator
	for email, addr := range addrData {
		if addr.ID == mainShare.AddressID {
			defaultAddrEmail = email
			break
		}
	}

	d.manager = manager
	d.client = client
	d.userKR = userKR
	d.addrKRs = addrKRs
	d.addrData = addrData
	d.mainShare = mainShare
	d.mainShareKR = mainShareKR
	d.defaultAddrKR = mainShareAddrKR
	d.defaultAddrEmail = defaultAddrEmail

	d.apiMu.Lock()
	d.apiShareID = mainShare.ShareID
	d.apiVolumeID = mainShare.VolumeID
	d.apiMu.Unlock()

	if !d.routerConfigured() {
		log.Debug("ProtonDriveV2: no Router configured, files are streamed through OpenList (native proxy)")
	}

	return nil
}

// Drop releases the Proton session. We deliberately do not call AuthDelete so a
// shared account session is not invalidated for other clients.
func (d *ProtonDriveV2) Drop(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if d.manager != nil {
		d.manager.Close()
	}
	d.manager = nil
	d.client = nil
	d.userKR = nil
	d.addrKRs = nil
	d.addrData = nil
	d.mainShare = nil
	d.mainShareKR = nil
	d.defaultAddrKR = nil
	d.defaultAddrEmail = ""

	d.apiMu.Lock()
	d.apiShareID = ""
	d.apiVolumeID = ""
	d.apiMu.Unlock()
	return nil
}

// List enumerates a folder and decrypts the names of its children.
func (d *ProtonDriveV2) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	if d.client == nil || d.mainShare == nil {
		return nil, fmt.Errorf("proton client is not initialized")
	}

	entries, err := d.listDirectory(ctx, dir.GetID())
	if err != nil {
		return nil, fmt.Errorf("failed to list directory %q: %w", dir.GetID(), err)
	}

	// Resolve plaintext sizes for files concurrently. Proton's Link.Size is the
	// encrypted size, so reporting it makes clients stall near 100%.
	sizes := make([]int64, len(entries))
	var wg sync.WaitGroup
	sem := make(chan struct{}, 6)
	for i := range entries {
		if entries[i].isFolder {
			sizes[i] = entries[i].link.Size
			continue
		}
		wg.Add(1)
		sem <- struct{}{}
		go func(idx int) {
			defer wg.Done()
			defer func() { <-sem }()
			sizes[idx] = d.filePlainSize(ctx, entries[idx].link)
		}(i)
	}
	wg.Wait()

	objs := make([]model.Obj, 0, len(entries))
	for i, entry := range entries {
		objs = append(objs, &model.Object{
			ID:       entry.link.LinkID,
			Name:     entry.name,
			Size:     sizes[i],
			Modified: time.Unix(entry.link.ModifyTime, 0),
			IsFolder: entry.isFolder,
		})
	}
	return objs, nil
}

// Link returns how a file can be read.
func (d *ProtonDriveV2) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	if d.client == nil || d.mainShare == nil {
		return nil, fmt.Errorf("proton client is not initialized")
	}

	link, err := d.getLink(ctx, file.GetID())
	if err != nil {
		return nil, err
	}
	if link.Type != proton.LinkTypeFile {
		return nil, fmt.Errorf("cannot stream a non-file link %q", file.GetID())
	}
	if link.FileProperties == nil {
		return nil, fmt.Errorf("link %q has no file properties", file.GetID())
	}

	if !d.routerConfigured() {
		return d.nativeLink(ctx, link)
	}

	nodeKR, err := d.getLinkKR(ctx, link)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve the node keyring: %w", err)
	}

	sessionKey, err := link.GetSessionKey(nodeKR)
	if err != nil {
		return nil, fmt.Errorf("failed to get the file session key: %w", err)
	}
	keyHex := hex.EncodeToString(sessionKey.Key)

	// Proton's Link.Size is the ENCRYPTED size; the download length must be the
	// PLAINTEXT size (active revision xattr), otherwise clients stall near 100%.
	size := d.filePlainSize(ctx, link)
	if size <= 0 {
		return nil, fmt.Errorf("failed to resolve the plaintext size for %q", file.GetID())
	}

	expire := int64(0)
	if d.TokenTTL > 0 {
		expire = time.Now().Add(time.Duration(d.TokenTTL) * time.Second).Unix()
	}

	signedURL := buildSignedURL(signedStreamParams{
		RouterURL:   d.RouterURL,
		ProviderTag: d.providerTag(),
		ShareID:     d.mainShare.ShareID,
		LinkID:      link.LinkID,
		RevisionID:  link.FileProperties.ActiveRevision.ID,
		KeyHex:      keyHex,
		Size:        size,
		Name:        file.GetName(),
		Expire:      expire,
		HMACSecret:  d.HMACSecret,
	})

	return &model.Link{URL: signedURL}, nil
}

// ensureReady verifies that Init has successfully initialised the driver.
func (d *ProtonDriveV2) ensureReady() error {
	if d.client == nil || d.mainShare == nil {
		return fmt.Errorf("driver is not initialized")
	}
	return nil
}

// MakeDir creates a folder under parentDir.
func (d *ProtonDriveV2) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	if parentDir == nil {
		return nil, fmt.Errorf("parent dir is nil")
	}
	name := strings.TrimSpace(dirName)
	if name == "" {
		return nil, fmt.Errorf("empty directory name")
	}

	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	if err := d.ensureReady(); err != nil {
		return nil, err
	}

	parentLink, err := d.getLink(ctx, parentDir.GetID())
	if err != nil {
		return nil, fmt.Errorf("failed to get parent folder: %w", err)
	}
	id, err := d.createFolder(ctx, parentLink, name)
	if err != nil {
		return nil, fmt.Errorf("failed to create directory: %w", err)
	}
	return &model.Object{ID: id, Name: name, IsFolder: true, Modified: time.Now()}, nil
}

// Move moves srcObj into dstDir.
func (d *ProtonDriveV2) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	if srcObj == nil || dstDir == nil {
		return nil, fmt.Errorf("src or dst is nil")
	}

	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	if err := d.ensureReady(); err != nil {
		return nil, err
	}

	srcLink, err := d.getLink(ctx, srcObj.GetID())
	if err != nil {
		return nil, fmt.Errorf("failed to get source: %w", err)
	}
	if srcLink.ParentLinkID == "" {
		return nil, fmt.Errorf("cannot move the root folder")
	}
	dstParentLink, err := d.getLink(ctx, dstDir.GetID())
	if err != nil {
		return nil, fmt.Errorf("failed to get destination folder: %w", err)
	}
	if srcObj.IsDir() {
		if err := d.checkCircularMove(ctx, srcLink.LinkID, dstParentLink.LinkID); err != nil {
			return nil, err
		}
	}
	if err := d.moveLink(ctx, srcLink, dstParentLink, srcObj.GetName(), false); err != nil {
		return nil, fmt.Errorf("failed to move %q: %w", srcObj.GetName(), err)
	}
	return &model.Object{ID: srcObj.GetID(), Name: srcObj.GetName(), Size: srcObj.GetSize(), Modified: srcObj.ModTime(), IsFolder: srcObj.IsDir()}, nil
}

// Rename renames srcObj in place.
func (d *ProtonDriveV2) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	if srcObj == nil {
		return nil, fmt.Errorf("src is nil")
	}
	name := strings.TrimSpace(newName)
	if name == "" {
		return nil, fmt.Errorf("empty name")
	}

	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	if err := d.ensureReady(); err != nil {
		return nil, err
	}

	srcLink, err := d.getLink(ctx, srcObj.GetID())
	if err != nil {
		return nil, fmt.Errorf("failed to get source: %w", err)
	}
	if srcLink.ParentLinkID == "" {
		return nil, fmt.Errorf("cannot rename the root folder")
	}
	parentLink, err := d.getLink(ctx, srcLink.ParentLinkID)
	if err != nil {
		return nil, fmt.Errorf("failed to get parent folder: %w", err)
	}
	if err := d.moveLink(ctx, srcLink, parentLink, name, true); err != nil {
		return nil, fmt.Errorf("failed to rename %q: %w", srcObj.GetName(), err)
	}
	return &model.Object{ID: srcObj.GetID(), Name: name, Size: srcObj.GetSize(), Modified: srcObj.ModTime(), IsFolder: srcObj.IsDir()}, nil
}

// Copy is not implemented: Proton Drive has no cheap server side copy.
func (d *ProtonDriveV2) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	return nil, errs.NotImplement
}

// Remove moves obj (and, for folders, its contents) to the Proton trash.
func (d *ProtonDriveV2) Remove(ctx context.Context, obj model.Obj) error {
	if obj == nil {
		return fmt.Errorf("object is nil")
	}

	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	if err := d.ensureReady(); err != nil {
		return err
	}

	link, err := d.getLink(ctx, obj.GetID())
	if err != nil {
		return fmt.Errorf("failed to get object: %w", err)
	}
	if err := d.trashLink(ctx, link); err != nil {
		return fmt.Errorf("failed to remove %q: %w", obj.GetName(), err)
	}
	return nil
}

// checkCircularMove rejects moving a folder into itself or one of its
// descendants by walking the destination parent chain upwards.
func (d *ProtonDriveV2) checkCircularMove(ctx context.Context, srcLinkID, dstParentLinkID string) error {
	current := dstParentLinkID
	for i := 0; current != "" && i < 10000; i++ {
		if current == srcLinkID {
			return fmt.Errorf("cannot move a folder into itself or its subfolder")
		}
		link, err := d.getLink(ctx, current)
		if err != nil {
			return fmt.Errorf("failed to walk destination parents: %w", err)
		}
		current = link.ParentLinkID
	}
	return nil
}

// Put uploads a file into dstDir using the low-level go-proton-api client. The
// E2EE block encryption, upload and revision commit all happen locally; the
// returned object carries the plaintext size reported by the new revision.
func (d *ProtonDriveV2) Put(ctx context.Context, dstDir model.Obj, file model.FileStreamer, up driver.UpdateProgress) (model.Obj, error) {
	if dstDir == nil {
		return nil, fmt.Errorf("destination dir is nil")
	}
	if file == nil {
		return nil, fmt.Errorf("file stream is nil")
	}
	name := strings.TrimSpace(file.GetName())
	if name == "" {
		return nil, fmt.Errorf("empty file name")
	}
	if up == nil {
		up = func(float64) {}
	}

	d.writeMu.Lock()
	defer d.writeMu.Unlock()
	if err := d.ensureReady(); err != nil {
		return nil, err
	}

	parentLink, err := d.getLink(ctx, dstDir.GetID())
	if err != nil {
		return nil, fmt.Errorf("failed to get destination folder: %w", err)
	}

	// op.Put populates GetExist() when it wants us to overwrite an existing
	// file; in that case we publish a brand new revision on the existing link.
	existID := ""
	if exist := file.GetExist(); exist != nil {
		existID = exist.GetID()
	}

	reader := &driver.ReaderUpdatingProgress{
		Reader:         file,
		UpdateProgress: up,
	}
	limited := driver.NewLimitedUploadStream(ctx, reader)

	id, size, err := d.uploadFile(ctx, parentLink, name, file.ModTime(), limited, existID)
	if err != nil {
		return nil, fmt.Errorf("failed to upload file: %w", err)
	}
	return &model.Object{ID: id, Name: name, Size: size, Modified: file.ModTime(), IsFolder: false}, nil
}

// Ensure ProtonDriveV2 implements the driver interfaces
var (
	_ driver.Driver       = (*ProtonDriveV2)(nil)
	_ driver.MkdirResult  = (*ProtonDriveV2)(nil)
	_ driver.MoveResult   = (*ProtonDriveV2)(nil)
	_ driver.RenameResult = (*ProtonDriveV2)(nil)
	_ driver.CopyResult   = (*ProtonDriveV2)(nil)
	_ driver.Remove       = (*ProtonDriveV2)(nil)
	_ driver.PutResult    = (*ProtonDriveV2)(nil)
)
