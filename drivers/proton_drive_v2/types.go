package proton_drive_v2

// MethodProtonBlocks is the driver.Other method that exposes the encrypted block
// manifest of a file revision.
//
// It MUST stay in sync with the constant used by the OpenList HTTP handler in
// server/handles/fs_proton.go.
const MethodProtonBlocks = "proton_blocks"

// blockManifest describes one encrypted Proton Drive block.
type blockManifest struct {
	// Index is the 1-based block index as reported by the Proton API.
	Index int `json:"index"`
	// URL is the storage URL of the still-encrypted block.
	URL string `json:"url"`
	// Token is the per-block storage token that must be sent as the
	// "pm-storage-token" header when downloading URL (may be empty).
	Token string `json:"token,omitempty"`
	// PlainSize is the decrypted block size in bytes, or -1 when unknown.
	// GCM blocks cannot be partially decrypted, so a node needs full blocks
	// plus these sizes to map plaintext ranges onto blocks.
	PlainSize int64 `json:"plain_size"`
}

// protonBlocksResponse is the payload returned by MethodProtonBlocks.
type protonBlocksResponse struct {
	ShareID    string          `json:"sid"`
	LinkID     string          `json:"lid"`
	RevisionID string          `json:"rev"`
	Blocks     []blockManifest `json:"blocks"`
}
