package mega_v2

import (
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/t3rm1n4l/go-mega"
)

// MegaV2Object implements model.Obj and stores additional metadata
// needed for generating signed redirect URLs.
type MegaV2Object struct {
	// Core fields from mega.Node
	node *mega.Node

	// Extracted encryption metadata (only for files)
	nodeID string // Node hash
	keyHex string // 32-char hex (16-byte AES key)
	ivHex  string // 16-char hex (8-byte nonce)
}

// NewMegaV2Object creates a new MegaV2Object from a mega.Node.
// Extracts encryption metadata for files (needed for signed URLs).
func NewMegaV2Object(node *mega.Node, keyHex, ivHex string) *MegaV2Object {
	return &MegaV2Object{
		node:   node,
		nodeID: node.GetHash(),
		keyHex: keyHex,
		ivHex:  ivHex,
	}
}

// GetSize returns the file/folder size
func (m *MegaV2Object) GetSize() int64 {
	return m.node.GetSize()
}

// GetName returns the file/folder name
func (m *MegaV2Object) GetName() string {
	return m.node.GetName()
}

// ModTime returns the modification time
func (m *MegaV2Object) ModTime() time.Time {
	return m.node.GetTimeStamp()
}

// CreateTime returns the creation time (same as ModTime for MEGA)
func (m *MegaV2Object) CreateTime() time.Time {
	return m.node.GetTimeStamp()
}

// IsDir returns true if this is a directory
func (m *MegaV2Object) IsDir() bool {
	ntype := m.node.GetType()
	return ntype == mega.FOLDER || ntype == mega.ROOT || ntype == mega.INBOX || ntype == mega.TRASH
}

// GetHash returns hash info (not available for MEGA due to encryption)
func (m *MegaV2Object) GetHash() utils.HashInfo {
	// MEGA uses MD5 internally but we can't get the original file hash
	// because files are encrypted in the cloud
	return utils.HashInfo{}
}

// GetID returns the node hash (used as identifier)
func (m *MegaV2Object) GetID() string {
	return m.nodeID
}

// GetPath returns empty string (path-based routing not used)
func (m *MegaV2Object) GetPath() string {
	return ""
}

// GetNode returns the underlying mega.Node
func (m *MegaV2Object) GetNode() *mega.Node {
	return m.node
}

// GetKeyHex returns the AES key as hex string (for files only)
func (m *MegaV2Object) GetKeyHex() string {
	return m.keyHex
}

// GetIvHex returns the IV/nonce as hex string (for files only)
func (m *MegaV2Object) GetIvHex() string {
	return m.ivHex
}

// Ensure MegaV2Object implements model.Obj
var _ model.Obj = (*MegaV2Object)(nil)
