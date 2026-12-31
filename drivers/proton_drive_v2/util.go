package proton_drive_v2

import (
	"context"
	"fmt"
	"time"

	"github.com/ProtonMail/gopenpgp/v2/crypto"
	"github.com/henrybear327/go-proton-api"
)

// dirEntry is a decrypted child of a Proton Drive folder.
type dirEntry struct {
	link     *proton.Link
	name     string
	isFolder bool
}

// unlockAccount resolves the account keyrings by following the Proton account
// key hierarchy (user key -> address keys). It supports both the first-login
// flow (keyPass provided) and the reusable salted-key-pass flow (saltedKeyPass
// provided).
func unlockAccount(
	ctx context.Context,
	c *proton.Client,
	keyPass, saltedKeyPass []byte,
) (*crypto.KeyRing, map[string]*crypto.KeyRing, map[string]proton.Address, []byte, error) {
	user, err := c.GetUser(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	addrs, err := c.GetAddresses(ctx)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	if saltedKeyPass == nil {
		if keyPass == nil {
			return nil, nil, nil, nil, fmt.Errorf("either keyPass or saltedKeyPass must be provided")
		}
		// GetSalts is only exposed for a short window right after a
		// username/password login, which is exactly when we call it here.
		salts, err := c.GetSalts(ctx)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		saltedKeyPass, err = salts.SaltForKey(keyPass, user.Keys.Primary().ID)
		if err != nil {
			return nil, nil, nil, nil, err
		}
	}

	userKR, addrKRs, err := proton.Unlock(user, addrs, saltedKeyPass, nil)
	if err != nil {
		return nil, nil, nil, nil, err
	}

	addrData := make(map[string]proton.Address, len(addrs))
	for _, addr := range addrs {
		addrData[addr.Email] = addr
	}

	return userKR, addrKRs, addrData, saltedKeyPass, nil
}

// resolveMainShare returns the main share of the account's Drive volume, which
// is the entry point of the file tree.
//
// A Proton account can expose several active volumes (Drive, Photos, ...). Most
// newer accounts carry a Photos volume whose share is neither the main nor the
// primary share, so simply taking the last active volume would expose the wrong
// tree. We therefore look for the primary main share first and only fall back to
// the last active volume when the account does not expose one.
func resolveMainShare(ctx context.Context, c *proton.Client) (*proton.Share, error) {
	volumes, err := c.ListVolumes(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to list Proton volumes: %w", err)
	}

	activeShareIDs := make(map[string]struct{}, len(volumes))
	volumeIDByShare := make(map[string]string, len(volumes))
	lastActiveShareID := ""
	for i := range volumes {
		if volumes[i].State == proton.VolumeStateActive {
			activeShareIDs[volumes[i].Share.ShareID] = struct{}{}
			volumeIDByShare[volumes[i].Share.ShareID] = volumes[i].VolumeID
			lastActiveShareID = volumes[i].Share.ShareID
		}
	}

	// Prefer the Drive main share (type = main, flags = primary), which skips
	// extra volumes such as Photos that are listed after the Drive volume.
	if shares, err := c.ListShares(ctx, true); err == nil {
		for i := range shares {
			share := shares[i]
			if share.Type != proton.ShareTypeMain ||
				share.Flags != proton.PrimaryShare ||
				share.State != proton.ShareStateActive {
				continue
			}
			if _, ok := activeShareIDs[share.ShareID]; !ok {
				continue
			}
			mainShare, err := c.GetShare(ctx, share.ShareID)
			if err != nil {
				return nil, fmt.Errorf("failed to get the main share %q: %w", share.ShareID, err)
			}
			if mainShare.VolumeID == "" {
				mainShare.VolumeID = volumeIDByShare[mainShare.ShareID]
			}
			return &mainShare, nil
		}
	}

	if lastActiveShareID == "" {
		return nil, fmt.Errorf("no active Proton volume found")
	}

	share, err := c.GetShare(ctx, lastActiveShareID)
	if err != nil {
		return nil, fmt.Errorf("failed to get the main share %q: %w", lastActiveShareID, err)
	}
	if share.VolumeID == "" {
		share.VolumeID = volumeIDByShare[share.ShareID]
	}
	return &share, nil
}

// getLink fetches a link (node) from the main share.
func (d *ProtonDriveV2) getLink(ctx context.Context, linkID string) (*proton.Link, error) {
	if linkID == "" {
		return nil, fmt.Errorf("link id cannot be empty")
	}
	link, err := d.client.GetLink(ctx, d.mainShare.ShareID, linkID)
	if err != nil {
		return nil, err
	}
	return &link, nil
}

// getLinkKRByID resolves the node keyring of a link, walking up the parent
// chain. An empty linkID refers to the root link's (non-existent) parent and
// therefore yields the main share keyring.
func (d *ProtonDriveV2) getLinkKRByID(ctx context.Context, linkID string) (*crypto.KeyRing, error) {
	if linkID == "" {
		return d.mainShareKR, nil
	}
	link, err := d.getLink(ctx, linkID)
	if err != nil {
		return nil, err
	}
	return d.getLinkKR(ctx, link)
}

// getLinkKR resolves the node keyring of a link by decrypting its node
// passphrase with the parent node keyring.
func (d *ProtonDriveV2) getLinkKR(ctx context.Context, link *proton.Link) (*crypto.KeyRing, error) {
	if link == nil {
		return nil, fmt.Errorf("link cannot be nil")
	}

	if link.ParentLinkID == "" { // root link
		sigKR, err := d.getSignatureVerificationKeyring([]string{link.SignatureEmail})
		if err != nil {
			return nil, err
		}
		return link.GetKeyRing(d.mainShareKR, sigKR)
	}

	parentLink, err := d.getLink(ctx, link.ParentLinkID)
	if err != nil {
		return nil, err
	}
	parentKR, err := d.getLinkKR(ctx, parentLink)
	if err != nil {
		return nil, err
	}
	sigKR, err := d.getSignatureVerificationKeyring([]string{link.SignatureEmail})
	if err != nil {
		return nil, err
	}
	return link.GetKeyRing(parentKR, sigKR)
}

// getSignatureVerificationKeyring builds a keyring used to verify detached
// signatures. It collects the address keyrings of the given emails plus any
// extra keyrings passed in (e.g. a node keyring used to re-sign child names).
func (d *ProtonDriveV2) getSignatureVerificationKeyring(emails []string, extraKRs ...*crypto.KeyRing) (*crypto.KeyRing, error) {
	kr, err := crypto.NewKeyRing(nil)
	if err != nil {
		return nil, err
	}

	for _, email := range emails {
		addr, ok := d.addrData[email]
		if !ok {
			continue
		}
		if addrKR, ok := d.addrKRs[addr.ID]; ok && addrKR != nil {
			if err := addKeysFromKR(kr, addrKR); err != nil {
				return nil, err
			}
		}
	}

	for _, extra := range extraKRs {
		if err := addKeysFromKR(kr, extra); err != nil {
			return nil, err
		}
	}

	if kr.CountEntities() == 0 {
		return nil, fmt.Errorf("no keyring available for signature verification")
	}
	return kr, nil
}

// addKeysFromKR copies every key from the source keyrings into dst.
func addKeysFromKR(dst *crypto.KeyRing, src ...*crypto.KeyRing) error {
	for _, kr := range src {
		if kr == nil {
			continue
		}
		for _, key := range kr.GetKeys() {
			if err := dst.AddKey(key); err != nil {
				return err
			}
		}
	}
	return nil
}

// listDirectory lists a folder and decrypts each child's name.
func (d *ProtonDriveV2) listDirectory(ctx context.Context, folderLinkID string) ([]*dirEntry, error) {
	folderLink, err := d.getLink(ctx, folderLinkID)
	if err != nil {
		return nil, err
	}

	if folderLink.State != proton.LinkStateActive {
		return nil, nil
	}

	children, err := d.client.ListChildren(ctx, d.mainShare.ShareID, folderLinkID, true)
	if err != nil {
		return nil, err
	}
	if len(children) == 0 {
		return nil, nil
	}

	parentKR, err := d.getLinkKRByID(ctx, folderLink.ParentLinkID)
	if err != nil {
		return nil, err
	}
	folderSigKR, err := d.getSignatureVerificationKeyring([]string{folderLink.SignatureEmail})
	if err != nil {
		return nil, err
	}
	folderKR, err := folderLink.GetKeyRing(parentKR, folderSigKR)
	if err != nil {
		return nil, err
	}

	entries := make([]*dirEntry, 0, len(children))
	for i := range children {
		child := children[i]
		if child.State != proton.LinkStateActive {
			continue
		}
		sigKR, err := d.getSignatureVerificationKeyring([]string{child.NameSignatureEmail, child.SignatureEmail})
		if err != nil {
			return nil, err
		}
		name, err := child.GetName(folderKR, sigKR)
		if err != nil {
			return nil, err
		}
		entries = append(entries, &dirEntry{
			link:     &children[i],
			name:     name,
			isFolder: child.Type == proton.LinkTypeFolder,
		})
	}

	return entries, nil
}

// plainSizeEntry caches a file's plaintext size for its active revision.
type plainSizeEntry struct {
	revID string
	size  int64
	exp   time.Time
}

// plaintextSize returns the file's PLAINTEXT size (decrypted from the active
// revision xattr) plus the active revision ID.
//
// Proton's Link.Size / RevisionMetadata.Size report the ENCRYPTED size, which
// is larger than the plaintext; using it as the download length makes clients
// stall at ~99%. The xattr is the authoritative plaintext size.
func (d *ProtonDriveV2) plaintextSize(ctx context.Context, link *proton.Link) (int64, string, error) {
	if link == nil || link.FileProperties == nil {
		return 0, "", fmt.Errorf("link %q is not a file", linkIDOf(link))
	}

	revisions, err := d.client.ListRevisions(ctx, d.mainShare.ShareID, link.LinkID)
	if err != nil {
		return 0, "", err
	}

	var active *proton.RevisionMetadata
	for i := range revisions {
		if revisions[i].State == proton.RevisionStateActive {
			active = &revisions[i]
			break
		}
	}
	if active == nil {
		return 0, "", fmt.Errorf("no active revision for link %q", link.LinkID)
	}
	if active.XAttr == "" {
		return 0, active.ID, nil
	}

	nodeKR, err := d.getLinkKR(ctx, link)
	if err != nil {
		return 0, active.ID, err
	}
	sigKR, err := d.getSignatureVerificationKeyring([]string{active.SignatureEmail})
	if err != nil {
		return 0, active.ID, err
	}
	xattr, err := active.GetDecXAttrString(sigKR, nodeKR)
	if err != nil {
		return 0, active.ID, err
	}
	if xattr == nil {
		return 0, active.ID, nil
	}
	return xattr.Size, active.ID, nil
}

// filePlainSize resolves a file's plaintext size, using a short-lived cache and
// falling back to Link.Size (encrypted) only when the lookup fails.
func (d *ProtonDriveV2) filePlainSize(ctx context.Context, link *proton.Link) int64 {
	if link == nil {
		return 0
	}
	revID := ""
	if link.FileProperties != nil {
		revID = link.FileProperties.ActiveRevision.ID
	}
	if v, ok := d.sizeCache.Load(link.LinkID); ok {
		if e, ok := v.(plainSizeEntry); ok && e.revID == revID && time.Now().Before(e.exp) {
			return e.size
		}
	}

	size, activeRevID, err := d.plaintextSize(ctx, link)
	if err != nil || size <= 0 {
		return link.Size
	}
	d.sizeCache.Store(link.LinkID, plainSizeEntry{revID: activeRevID, size: size, exp: time.Now().Add(30 * time.Minute)})
	return size
}

// linkIDOf returns a link's ID safely (for error messages).
func linkIDOf(link *proton.Link) string {
	if link == nil {
		return ""
	}
	return link.LinkID
}
