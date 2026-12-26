package proton_drive_v2

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"sort"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/stream"
	"github.com/OpenListTeam/OpenList/v4/pkg/http_range"
	"github.com/ProtonMail/gopenpgp/v2/crypto"
	"github.com/henrybear327/go-proton-api"
)

// fileContent holds everything needed to read a file's plaintext: the ordered
// content blocks, their PLAINTEXT sizes, the file session key and the node
// keyring (used to decrypt the per-block detached signatures).
type fileContent struct {
	blocks     []proton.Block
	plainSizes []int64
	sessionKey *crypto.SessionKey
	nodeKR     *crypto.KeyRing
}

// revisionContent resolves the content of a file revision.
//
// It is shared by the proton_blocks manifest endpoint and by the native
// (in-process) download path.
func (d *ProtonDriveV2) revisionContent(ctx context.Context, link *proton.Link, revisionID string) (*fileContent, error) {
	nodeKR, err := d.getLinkKR(ctx, link)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve the node keyring: %w", err)
	}

	sessionKey, err := link.GetSessionKey(nodeKR)
	if err != nil {
		return nil, fmt.Errorf("failed to get the file session key: %w", err)
	}

	revision, err := d.client.GetRevisionAllBlocks(ctx, d.mainShare.ShareID, link.LinkID, revisionID)
	if err != nil {
		return nil, fmt.Errorf("failed to fetch the revision blocks: %w", err)
	}

	// Block plaintext sizes come from the decrypted revision xattr.
	var plainSizes []int64
	sigKR, err := d.getSignatureVerificationKeyring([]string{revision.SignatureEmail})
	if err != nil {
		return nil, err
	}
	if xattr, err := revision.GetDecXAttrString(sigKR, nodeKR); err != nil {
		return nil, err
	} else if xattr != nil {
		plainSizes = xattr.BlockSizes
	}

	blocks := revision.Blocks
	sort.SliceStable(blocks, func(i, j int) bool { return blocks[i].Index < blocks[j].Index })

	return &fileContent{
		blocks:     blocks,
		plainSizes: plainSizes,
		sessionKey: sessionKey,
		nodeKR:     nodeKR,
	}, nil
}

// nativeLink builds a link that fetches and decrypts the file inside OpenList.
func (d *ProtonDriveV2) nativeLink(ctx context.Context, link *proton.Link) (*model.Link, error) {
	if link.FileProperties == nil || link.FileProperties.ActiveRevision.ID == "" {
		return nil, fmt.Errorf("link %q has no active revision", link.LinkID)
	}

	content, err := d.revisionContent(ctx, link, link.FileProperties.ActiveRevision.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to resolve the content of %q: %w", link.LinkID, err)
	}

	return &model.Link{
		RangeReader: d.nativeRangeReader(content),
	}, nil
}

// nativeRangeReader streams a file by downloading its encrypted content blocks
// and decrypting them inside OpenList.
//
// Proton blocks cannot be partially decrypted, so every touched block is read
// whole; ranges are mapped onto blocks using the plaintext block sizes taken
// from the revision xattr.
func (d *ProtonDriveV2) nativeRangeReader(content *fileContent) stream.RateLimitRangeReaderFunc {
	return stream.RateLimitRangeReaderFunc(func(ctx context.Context, httpRange http_range.Range) (io.ReadCloser, error) {
		if content == nil || content.sessionKey == nil {
			return nil, fmt.Errorf("missing file session key")
		}

		slices, err := planRanges(content.plainSizes, httpRange.Start, httpRange.Length)
		if err != nil {
			return nil, err
		}
		if len(slices) == 0 {
			return io.NopCloser(bytes.NewReader(nil)), nil
		}

		client := d.protonClient()
		if client == nil {
			return nil, fmt.Errorf("proton client is not initialized")
		}

		return &blockReader{
			ctx:     ctx,
			d:       d,
			client:  client,
			content: content,
			slices:  slices,
		}, nil
	})
}

// blockReader decrypts and yields the planned block slices one block at a time,
// so memory stays bounded by a single block instead of the whole file.
type blockReader struct {
	ctx     context.Context
	d       *ProtonDriveV2
	client  *proton.Client
	content *fileContent
	slices  []blockSlice

	pos     int
	current *bytes.Reader
}

func (r *blockReader) Read(p []byte) (int, error) {
	for {
		if r.current != nil {
			n, err := r.current.Read(p)
			if err == io.EOF {
				r.current = nil
				if n > 0 {
					return n, nil
				}
				continue
			}
			return n, err
		}

		if r.pos >= len(r.slices) {
			return 0, io.EOF
		}
		slice := r.slices[r.pos]
		r.pos++

		if slice.index < 0 || slice.index >= len(r.content.blocks) {
			return 0, fmt.Errorf("block index %d out of range", slice.index)
		}
		block := r.content.blocks[slice.index]
		plain, err := r.d.readBlockPlain(r.ctx, r.client, block, r.content)
		if err != nil {
			return 0, fmt.Errorf("failed to read block %d: %w", block.Index, err)
		}
		if int64(len(plain)) < slice.offset+slice.length {
			return 0, fmt.Errorf("block %d returned %d plaintext bytes, need %d",
				block.Index, len(plain), slice.offset+slice.length)
		}
		r.current = bytes.NewReader(plain[slice.offset : slice.offset+slice.length])
	}
}

func (r *blockReader) Close() error { return nil }

// readBlockPlain downloads one encrypted block, decrypts it with the file
// session key and verifies its detached signature when one is present.
func (d *ProtonDriveV2) readBlockPlain(ctx context.Context, client *proton.Client, block proton.Block, content *fileContent) ([]byte, error) {
	if block.BareURL == "" {
		return nil, fmt.Errorf("block %d has no URL", block.Index)
	}

	body, err := client.GetBlock(ctx, block.BareURL, block.Token)
	if err != nil {
		return nil, err
	}
	defer func() { _ = body.Close() }()

	raw, err := io.ReadAll(body)
	if err != nil {
		return nil, err
	}

	plain, err := content.sessionKey.Decrypt(raw)
	if err != nil {
		return nil, err
	}
	if err := d.verifyBlockSignature(block, plain, content); err != nil {
		return nil, err
	}
	return plain.GetBinary(), nil
}

// verifyBlockSignature checks the detached, node-key-encrypted signature that
// Proton stores next to a block. Blocks signed by a key we do not hold (or
// without any signature) are accepted as-is: the OpenPGP data packet already
// carries an integrity check keyed by the file session key.
func (d *ProtonDriveV2) verifyBlockSignature(block proton.Block, plain *crypto.PlainMessage, content *fileContent) error {
	if strings.TrimSpace(block.EncSignature) == "" || strings.TrimSpace(block.SignatureEmail) == "" {
		return nil
	}

	sigKR, err := d.signatureKeyRing(block.SignatureEmail)
	if err != nil {
		// The signer may be another account (shared item); fall back to the
		// session-key integrity check.
		return nil
	}
	sig, err := crypto.NewPGPMessageFromArmored(block.EncSignature)
	if err != nil {
		return fmt.Errorf("block %d has an invalid signature: %w", block.Index, err)
	}
	if err := sigKR.VerifyDetachedEncrypted(plain, sig, content.nodeKR, time.Now().Unix()); err != nil {
		return fmt.Errorf("block %d signature verification failed: %w", block.Index, err)
	}
	return nil
}

// protonClient returns the current Proton client (may be nil).
func (d *ProtonDriveV2) protonClient() *proton.Client {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.client
}

// signatureKeyRing resolves the verification keyring of an email address.
func (d *ProtonDriveV2) signatureKeyRing(email string) (*crypto.KeyRing, error) {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.getSignatureVerificationKeyring([]string{email})
}

// blockSlice is a plaintext slice inside one content block.
type blockSlice struct {
	index  int   // position in the block list
	offset int64 // offset inside the block's plaintext
	length int64 // number of plaintext bytes
}

// planRanges maps a requested plaintext range onto the content blocks that must
// be downloaded. A negative length means "until the end of the file".
func planRanges(blockSizes []int64, start, length int64) ([]blockSlice, error) {
	total := int64(0)
	for i, size := range blockSizes {
		if size <= 0 {
			return nil, fmt.Errorf("block %d has an unknown plaintext size", i)
		}
		total += size
	}

	if start < 0 {
		return nil, fmt.Errorf("negative range start %d", start)
	}
	if start > total {
		return nil, fmt.Errorf("range start %d is beyond the file size %d", start, total)
	}
	if length < 0 || start+length > total {
		length = total - start
	}
	if length == 0 {
		return nil, nil
	}

	slices := make([]blockSlice, 0, 4)
	offset := int64(0)
	for i, size := range blockSizes {
		if offset+size <= start {
			offset += size
			continue
		}
		begin := int64(0)
		if start > offset {
			begin = start - offset
		}
		take := length
		if avail := size - begin; take > avail {
			take = avail
		}
		slices = append(slices, blockSlice{index: i, offset: begin, length: take})
		length -= take
		offset += size
		if length == 0 {
			break
		}
	}

	if length > 0 {
		return nil, fmt.Errorf("block sizes do not cover the requested range (%d bytes missing)", length)
	}
	return slices, nil
}
