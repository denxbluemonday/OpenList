package mega_v2

import (
	"context"
	"errors"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/pquerna/otp/totp"
	log "github.com/sirupsen/logrus"
	"github.com/t3rm1n4l/go-mega"
)

// MegaV2 is a Control Plane driver for MEGA.
//
// It lists folders and either generates signed redirect URLs for the Smart
// Router / Egress Node, or (when no router is configured) downloads and
// decrypts files through OpenList itself.
type MegaV2 struct {
	model.Storage
	Addition

	// MEGA session
	client *mega.Mega

	// public is set when the storage runs from a public_url (no account).
	public *publicClient

	// Mutex to protect session (prevent concurrent login attempts)
	mu sync.RWMutex
}

// errPublicReadOnly is returned by write operations in public_url mode.
var errPublicReadOnly = errors.New("mega_v2: public link mode is read-only")

// Config returns the driver configuration.
//
// When the Egress Node is not fully configured the driver streams files by
// itself, so OpenList must proxy the content instead of redirecting to a URL.
func (d *MegaV2) Config() driver.Config {
	cfg := config
	// d.Email/d.PublicURL is empty while the driver info is registered, so the
	// admin form keeps offering every proxy policy for the Egress Node mode.
	if (d.Email != "" || strings.TrimSpace(d.PublicURL) != "") && !d.routerConfigured() {
		cfg.OnlyProxy = true
		cfg.NoLinkURL = true
	}
	return cfg
}

// GetAddition returns the additional configuration
func (d *MegaV2) GetAddition() driver.Additional {
	return &d.Addition
}

// Init initializes the MEGA session, or the anonymous public-link client when
// public_url is configured (no login in that case).
func (d *MegaV2) Init(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	if strings.TrimSpace(d.PublicURL) != "" {
		return d.initPublic(ctx)
	}
	if strings.TrimSpace(d.Email) == "" || d.Password == "" {
		return fmt.Errorf("mega_v2: email and password are required unless public_url is set")
	}

	// Create new MEGA client
	d.client = mega.New()

	// Handle 2FA
	var twoFACode = d.TwoFACode
	if d.TwoFASecret != "" {
		code, err := totp.GenerateCode(d.TwoFASecret, time.Now())
		if err != nil {
			return fmt.Errorf("generate totp code failed: %w", err)
		}
		twoFACode = code
	}

	// Login to MEGA
	err := d.client.MultiFactorLogin(d.Email, d.Password, twoFACode)
	if err != nil {
		return fmt.Errorf("mega login failed: %w", err)
	}

	log.Debugf("MegaV2: Successfully logged in as %s", d.Email)
	if !d.routerConfigured() {
		log.Debug("MegaV2: no Egress Node configured, files are streamed through OpenList (native proxy)")
	}
	return nil
}

// Drop cleans up the MEGA session
func (d *MegaV2) Drop(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	// MEGA client doesn't have explicit logout
	d.client = nil
	d.public = nil
	return nil
}

// GetRoot returns the root folder node
func (d *MegaV2) GetRoot(ctx context.Context) (model.Obj, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	if d.public != nil {
		return d.publicRoot(ctx)
	}

	var rootNode *mega.Node
	if d.RootFolderID != "" {
		// Use custom root folder
		rootNode = d.client.FS.HashLookup(d.RootFolderID)
		if rootNode == nil {
			return nil, fmt.Errorf("root folder not found: %s", d.RootFolderID)
		}
	} else {
		// Use default Cloud Drive root
		rootNode = d.client.FS.GetRoot()
	}

	// Root doesn't need encryption metadata
	return NewMegaV2Object(rootNode, "", ""), nil
}

// List returns the contents of a folder
func (d *MegaV2) List(ctx context.Context, dir model.Obj, args model.ListArgs) ([]model.Obj, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	if d.public != nil {
		return d.listPublic(ctx, dir)
	}

	megaObj, ok := dir.(*MegaV2Object)
	if !ok {
		log.Errorf("MegaV2 List: cannot convert dir to MegaV2Object: %+v", dir)
		return nil, fmt.Errorf("invalid directory object type")
	}

	// Get children nodes
	nodes, err := d.client.FS.GetChildren(megaObj.node)
	if err != nil {
		return nil, fmt.Errorf("failed to get children: %w", err)
	}

	// Use map to deduplicate by name (MEGA allows same-named files)
	// Take the most recent if duplicate exists
	objMap := make(map[string]*MegaV2Object)

	for _, node := range nodes {
		ntype := node.GetType()
		if ntype != mega.FILE && ntype != mega.FOLDER {
			continue
		}

		// For files, extract encryption metadata
		var keyHex, ivHex string
		if ntype == mega.FILE {
			_, keyHex, ivHex, err = extractNodeMeta(node)
			if err != nil {
				log.Warnf("MegaV2 List: failed to extract meta for %s: %v", node.GetName(), err)
				continue // Skip files we can't decrypt
			}
		}

		obj := NewMegaV2Object(node, keyHex, ivHex)

		// Deduplicate by name, keep newest
		if existing, found := objMap[node.GetName()]; found {
			if obj.ModTime().After(existing.ModTime()) {
				objMap[node.GetName()] = obj
			}
		} else {
			objMap[node.GetName()] = obj
		}
	}

	// Convert map to slice
	result := make([]model.Obj, 0, len(objMap))
	for _, obj := range objMap {
		result = append(result, obj)
	}

	return result, nil
}

// Link returns how a file can be read.
//
// With a fully configured Egress Node it returns a signed redirect URL that
// the router / egress node streams. Otherwise it returns a RangeReader that
// downloads and decrypts the file inside OpenList (native proxy).
func (d *MegaV2) Link(ctx context.Context, file model.Obj, args model.LinkArgs) (*model.Link, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	megaObj, ok := file.(*MegaV2Object)
	if !ok {
		return nil, fmt.Errorf("invalid file object type")
	}

	// Verify this is a file, not a folder
	if megaObj.IsDir() {
		return nil, fmt.Errorf("cannot generate link for directory")
	}

	if d.public != nil {
		return d.linkPublic(ctx, megaObj)
	}

	// No signed URL can be built without the Egress Node, so stream the file
	// through OpenList instead (native proxy).
	if !d.routerConfigured() {
		return &model.Link{
			RangeReader: d.nativeRangeReader(megaObj.node, megaObj.GetSize()),
		}, nil
	}

	// The signed URL carries the file's encryption metadata, which the Egress
	// Node uses to decrypt the stream.
	if megaObj.keyHex == "" || megaObj.ivHex == "" {
		return nil, fmt.Errorf("missing encryption metadata for file")
	}

	// Calculate expiration
	exp := calculateExpiration(d.tokenTTL())

	// Sessionless public-link mode: export the node's public handle and build a
	// stream URL carrying parameter "p" (no sid). The Egress Node / edge worker
	// then calls MEGA /cs with {"a":"g","g":1,"p":"<handle>"} without any session.
	if d.PublicLinkMode {
		publicHandle, err := exportPublicHandle(d.client, megaObj.node)
		if err != nil {
			return nil, err
		}
		signedURL := buildSignedURLPublicLink(
			d.RouterURL,
			d.providerTag(),
			megaObj.nodeID,
			publicHandle,
			megaObj.keyHex,
			megaObj.ivHex,
			megaObj.GetSize(),
			megaObj.GetName(),
			exp,
			d.HMACSecret,
		)
		return &model.Link{URL: signedURL}, nil
	}

	// Default private mode: requires a session ID from the logged-in MEGA client.
	sid := getSessionID(d.client)
	if sid == "" {
		return nil, fmt.Errorf("MEGA session ID is empty - not logged in or session expired")
	}

	// Build signed redirect URL with session ID
	signedURL := buildSignedURL(
		d.RouterURL,
		d.providerTag(),
		megaObj.nodeID,
		sid,
		megaObj.keyHex,
		megaObj.ivHex,
		megaObj.GetSize(),
		megaObj.GetName(),
		exp,
		d.HMACSecret,
	)

	// Return URL-only link (no data streaming from AList)
	// AList will issue HTTP 302 redirect to the Egress Node
	return &model.Link{
		URL: signedURL,
	}, nil
}

// ============================================================
// Write operations
// ============================================================

func (d *MegaV2) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) (model.Obj, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	if d.public != nil {
		return nil, errPublicReadOnly
	}

	parent, ok := parentDir.(*MegaV2Object)
	if !ok {
		return nil, fmt.Errorf("invalid directory object type")
	}
	name := strings.TrimSpace(dirName)
	if name == "" {
		return nil, fmt.Errorf("empty directory name")
	}
	node, err := d.client.CreateDir(name, parent.GetNode())
	if err != nil {
		return nil, fmt.Errorf("failed to create directory: %w", err)
	}
	return NewMegaV2Object(node, "", ""), nil
}

func (d *MegaV2) Move(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	if d.public != nil {
		return nil, errPublicReadOnly
	}

	src, ok := srcObj.(*MegaV2Object)
	if !ok {
		return nil, fmt.Errorf("invalid source object type")
	}
	dst, ok := dstDir.(*MegaV2Object)
	if !ok {
		return nil, fmt.Errorf("invalid destination object type")
	}
	if err := d.client.Move(src.GetNode(), dst.GetNode()); err != nil {
		return nil, fmt.Errorf("failed to move: %w", err)
	}
	return NewMegaV2Object(src.GetNode(), src.GetKeyHex(), src.GetIvHex()), nil
}

func (d *MegaV2) Rename(ctx context.Context, srcObj model.Obj, newName string) (model.Obj, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	if d.public != nil {
		return nil, errPublicReadOnly
	}

	src, ok := srcObj.(*MegaV2Object)
	if !ok {
		return nil, fmt.Errorf("invalid source object type")
	}
	name := strings.TrimSpace(newName)
	if name == "" {
		return nil, fmt.Errorf("empty name")
	}
	if err := d.client.Rename(src.GetNode(), name); err != nil {
		return nil, fmt.Errorf("failed to rename: %w", err)
	}
	return NewMegaV2Object(src.GetNode(), src.GetKeyHex(), src.GetIvHex()), nil
}

func (d *MegaV2) Copy(ctx context.Context, srcObj, dstDir model.Obj) (model.Obj, error) {
	// go-mega has no server side copy operation.
	return nil, errs.NotImplement
}

func (d *MegaV2) Remove(ctx context.Context, obj model.Obj) error {
	d.mu.RLock()
	defer d.mu.RUnlock()

	if d.public != nil {
		return errPublicReadOnly
	}

	node, ok := obj.(*MegaV2Object)
	if !ok {
		return fmt.Errorf("invalid object type")
	}
	// Delete(node, destroy): destroy=false moves the node (and its children) to
	// the MEGA trash, destroy=true deletes it permanently.
	return d.client.Delete(node.GetNode(), !d.MoveToTrash)
}

func (d *MegaV2) Put(ctx context.Context, dstDir model.Obj, stream model.FileStreamer, up driver.UpdateProgress) (model.Obj, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

	if d.public != nil {
		return nil, errPublicReadOnly
	}

	dst, ok := dstDir.(*MegaV2Object)
	if !ok {
		return nil, fmt.Errorf("invalid destination object type")
	}
	if stream == nil {
		return nil, fmt.Errorf("file stream is nil")
	}
	name := strings.TrimSpace(stream.GetName())
	if name == "" {
		return nil, fmt.Errorf("empty file name")
	}
	if up == nil {
		up = func(float64) {}
	}

	// MEGA needs the exact file size up front; cache unknown length streams.
	size := stream.GetSize()
	if size < 0 {
		if _, err := stream.CacheFullAndWriter(nil, nil); err != nil {
			return nil, fmt.Errorf("failed to cache stream: %w", err)
		}
		size = stream.GetSize()
		if size < 0 {
			return nil, fmt.Errorf("failed to determine stream size")
		}
	}

	u, err := d.client.NewUpload(dst.GetNode(), name, size)
	if err != nil {
		return nil, fmt.Errorf("failed to start upload: %w", err)
	}

	reader := driver.NewLimitedUploadStream(ctx, stream)
	chunks := u.Chunks()
	for id := 0; id < chunks; id++ {
		if utils.IsCanceled(ctx) {
			return nil, ctx.Err()
		}
		_, chunkSize, err := u.ChunkLocation(id)
		if err != nil {
			return nil, err
		}
		chunk := make([]byte, chunkSize)
		n, err := io.ReadFull(reader, chunk)
		if err != nil && err != io.EOF {
			return nil, err
		}
		if n != len(chunk) {
			return nil, errors.New("chunk too short")
		}
		if err := u.UploadChunk(id, chunk); err != nil {
			return nil, fmt.Errorf("failed to upload chunk %d: %w", id, err)
		}
		up(float64(id+1) * 100 / float64(chunks))
	}

	node, err := u.Finish()
	if err != nil {
		return nil, fmt.Errorf("failed to finish upload: %w", err)
	}

	// Extract key/iv so the returned object can generate a download link
	// immediately, without waiting for a listing refresh.
	var keyHex, ivHex string
	if _, k, iv, metaErr := extractNodeMeta(node); metaErr == nil {
		keyHex, ivHex = k, iv
	}
	return NewMegaV2Object(node, keyHex, ivHex), nil
}

// ============================================================
// Public-link mode (public_url)
// ============================================================

// initPublic prepares the anonymous public-link client and validates the link.
func (d *MegaV2) initPublic(ctx context.Context) error {
	link, err := parseMegaPublicLink(d.PublicURL)
	if err != nil {
		return fmt.Errorf("mega_v2: %w", err)
	}
	client, err := newPublicClient(link, DefaultPublicAPIBase)
	if err != nil {
		return fmt.Errorf("mega_v2: %w", err)
	}

	if link.IsFolder {
		nodes, _, err := client.tree(ctx)
		if err != nil {
			return fmt.Errorf("mega_v2: gagal membaca folder publik: %w", err)
		}
		if link.File != "" {
			node := nodes[link.File]
			if node == nil || node.isDir {
				return fmt.Errorf("mega_v2: file %s tidak ada di folder publik", link.File)
			}
			client.single = node
		}
	} else {
		node, err := client.fetchSingleFile(ctx)
		if err != nil {
			return fmt.Errorf("mega_v2: gagal membaca file publik: %w", err)
		}
		client.single = node
	}

	d.public = client
	log.Debugf("MegaV2: public link mode active (folder=%v handle=%s)", link.IsFolder, link.Handle)
	return nil
}

// publicRoot returns the storage root in public_url mode.
func (d *MegaV2) publicRoot(ctx context.Context) (model.Obj, error) {
	if d.public.single != nil {
		return &MegaV2Object{
			nodeID: publicRootID,
			public: true,
			name:   "root",
			isDir:  true,
			ts:     time.Now(),
		}, nil
	}
	nodes, root, err := d.public.tree(ctx)
	if err != nil {
		return nil, err
	}
	if id := strings.TrimSpace(d.RootFolderID); id != "" {
		if node := nodes[id]; node != nil {
			return newPublicMegaV2Object(node), nil
		}
		return nil, fmt.Errorf("mega_v2: folder %s tidak ada di link publik", id)
	}
	return newPublicMegaV2Object(root), nil
}

// listPublic serves List in public_url mode.
func (d *MegaV2) listPublic(ctx context.Context, dir model.Obj) ([]model.Obj, error) {
	if d.public.single != nil {
		if strings.TrimSpace(dir.GetID()) != publicRootID {
			return nil, fmt.Errorf("mega_v2: direktori tidak dikenal pada link file publik")
		}
		return []model.Obj{newPublicMegaV2Object(d.public.single)}, nil
	}
	nodes, _, err := d.public.tree(ctx)
	if err != nil {
		return nil, err
	}
	node := nodes[strings.TrimSpace(dir.GetID())]
	if node == nil {
		return nil, fmt.Errorf("mega_v2: folder %q tidak ada di link publik", dir.GetID())
	}
	if !node.isDir {
		return nil, fmt.Errorf("mega_v2: %q bukan folder", node.name)
	}
	out := make([]model.Obj, 0, len(node.children))
	for _, child := range node.children {
		out = append(out, newPublicMegaV2Object(child))
	}
	return out, nil
}

// providerTag returns the configured provider tag or the default "mega" (the
// router/worker only accept the provider name "mega").
func (d *MegaV2) providerTag() string {
	if v := strings.TrimSpace(d.ProviderTag); v != "" {
		return v
	}
	return "mega"
}

// linkPublic serves Link in public_url mode: a signed Egress Node URL when the
// router is configured, otherwise an in-process decrypting RangeReader.
func (d *MegaV2) linkPublic(ctx context.Context, obj *MegaV2Object) (*model.Link, error) {
	if obj.keyHex == "" || obj.ivHex == "" {
		return nil, fmt.Errorf("mega_v2: metadata enkripsi file publik tidak lengkap")
	}
	if !d.routerConfigured() {
		node := &publicNode{
			hash: obj.GetID(),
			size: obj.GetSize(),
			key:  mustHex(obj.keyHex),
			iv:   mustHex(obj.ivHex),
		}
		return &model.Link{RangeReader: d.publicRangeReader(node)}, nil
	}

	exp := calculateExpiration(d.tokenTTL())
	var signedURL string
	if d.public.link.IsFolder {
		signedURL = buildSignedURLPublicFolder(
			d.RouterURL,
			d.providerTag(),
			obj.GetID(),
			d.public.link.Handle,
			obj.keyHex,
			obj.ivHex,
			obj.GetSize(),
			obj.GetName(),
			exp,
			d.HMACSecret,
		)
	} else {
		signedURL = buildSignedURLPublicLink(
			d.RouterURL,
			d.providerTag(),
			obj.GetID(),
			obj.GetID(),
			obj.keyHex,
			obj.ivHex,
			obj.GetSize(),
			obj.GetName(),
			exp,
			d.HMACSecret,
		)
	}
	return &model.Link{URL: signedURL}, nil
}

// Ensure MegaV2 implements the driver interfaces
var (
	_ driver.Driver       = (*MegaV2)(nil)
	_ driver.MkdirResult  = (*MegaV2)(nil)
	_ driver.MoveResult   = (*MegaV2)(nil)
	_ driver.RenameResult = (*MegaV2)(nil)
	_ driver.CopyResult   = (*MegaV2)(nil)
	_ driver.Remove       = (*MegaV2)(nil)
	_ driver.PutResult    = (*MegaV2)(nil)
)
