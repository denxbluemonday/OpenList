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
type MegaV2 struct {
	model.Storage
	Addition

	// MEGA session
	client *mega.Mega

	// Mutex to protect session (prevent concurrent login attempts)
	mu sync.RWMutex
}

// Config returns the driver configuration.
func (d *MegaV2) Config() driver.Config {
	cfg := config
	// d.Email is empty while the driver info is registered.
	if d.Email != "" && !d.routerConfigured() {
		cfg.OnlyProxy = true
		cfg.NoLinkURL = true
	}
	return cfg
}

// GetAddition returns the additional configuration
func (d *MegaV2) GetAddition() driver.Additional {
	return &d.Addition
}

// Init initializes the MEGA session
func (d *MegaV2) Init(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()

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
		log.Debug("MegaV2: no Router configured, files are streamed through OpenList (native proxy)")
	}
	return nil
}

// Drop cleans up the MEGA session
func (d *MegaV2) Drop(ctx context.Context) error {
	d.mu.Lock()
	defer d.mu.Unlock()

	// MEGA client doesn't have explicit logout
	d.client = nil
	return nil
}

// GetRoot returns the root folder node
func (d *MegaV2) GetRoot(ctx context.Context) (model.Obj, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()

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

	if !d.routerConfigured() {
		return &model.Link{
			RangeReader: d.nativeRangeReader(megaObj.node, megaObj.GetSize()),
		}, nil
	}

	if megaObj.keyHex == "" || megaObj.ivHex == "" {
		return nil, fmt.Errorf("missing encryption metadata for file")
	}

	// Calculate expiration
	exp := calculateExpiration(d.TokenTTL)

	if d.PublicLinkMode {
		publicHandle, err := exportPublicHandle(d.client, megaObj.node)
		if err != nil {
			return nil, err
		}
		signedURL := buildSignedURLPublicLink(
			d.RouterURL,
			d.ProviderTag,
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
		d.ProviderTag,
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
