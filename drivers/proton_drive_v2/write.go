package proton_drive_v2

import (
	"bytes"
	"context"
	"crypto/sha1"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/ProtonMail/gopenpgp/v2/crypto"
	"github.com/ProtonMail/gopenpgp/v2/helper"
	"github.com/henrybear327/go-proton-api"
)

const (
	// uploadBlockSize mirrors Proton's file content block size (4 MiB). Every
	// block is encrypted with the file's session key and signed with the node
	// keyring.
	uploadBlockSize = 4 * 1024 * 1024
	// uploadBatchSize is the number of blocks described by a single
	// RequestBlockUpload call.
	uploadBatchSize = 8

	// v2AppVersion / v2SDKVersion identify the client for the drive/v2 API
	// endpoints (move/rename), which Proton gates separately from the legacy
	// endpoints used for block uploads.
	v2AppVersion = "web-drive@5.2.0+adcb988d"
	v2SDKVersion = "js@0.24.0"
	v2UserAgent  = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/134.0.0.0 Safari/537.36"
)

// generatePassphrase returns a random base64 passphrase for a node key.
func generatePassphrase() (string, error) {
	token, err := crypto.RandomToken(32)
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(token), nil
}

// encryptWithSignature encrypts b with kr and signs the plaintext with addrKR.
func encryptWithSignature(kr, addrKR *crypto.KeyRing, b []byte) (string, string, error) {
	enc, err := kr.Encrypt(crypto.NewPlainMessage(b), nil)
	if err != nil {
		return "", "", err
	}
	encArm, err := enc.GetArmored()
	if err != nil {
		return "", "", err
	}

	sig, err := addrKR.SignDetached(crypto.NewPlainMessage(b))
	if err != nil {
		return "", "", err
	}
	sigArm, err := sig.GetArmored()
	if err != nil {
		return "", "", err
	}
	return encArm, sigArm, nil
}

// generateNodeKeys creates a fresh node key together with its encrypted
// passphrase and the passphrase signature.
func generateNodeKeys(parentKR, addrKR *crypto.KeyRing) (nodeKey, nodePassphrase, nodePassphraseSignature string, err error) {
	passphrase, err := generatePassphrase()
	if err != nil {
		return "", "", "", err
	}

	nodeKey, err = helper.GenerateKey("Drive key", "noreply@protonmail.com", []byte(passphrase), "x25519", 0)
	if err != nil {
		return "", "", "", err
	}

	nodePassphrase, nodePassphraseSignature, err = encryptWithSignature(parentKR, addrKR, []byte(passphrase))
	if err != nil {
		return "", "", "", err
	}
	return nodeKey, nodePassphrase, nodePassphraseSignature, nil
}

// getKeyRingFromNodeKey unlocks nodeKey using the passphrase that was encrypted
// with parentKR.
func getKeyRingFromNodeKey(parentKR, addrKR *crypto.KeyRing, nodeKey, nodePassphrase, nodePassphraseSignature string) (*crypto.KeyRing, error) {
	enc, err := crypto.NewPGPMessageFromArmored(nodePassphrase)
	if err != nil {
		return nil, err
	}
	dec, err := parentKR.Decrypt(enc, nil, crypto.GetUnixTime())
	if err != nil {
		return nil, err
	}

	sig, err := crypto.NewPGPSignatureFromArmored(nodePassphraseSignature)
	if err != nil {
		return nil, err
	}
	if err := addrKR.VerifyDetached(dec, sig, crypto.GetUnixTime()); err != nil {
		return nil, err
	}

	lockedKey, err := crypto.NewKeyFromArmored(nodeKey)
	if err != nil {
		return nil, err
	}
	unlockedKey, err := lockedKey.Unlock(dec.GetBinary())
	if err != nil {
		return nil, err
	}
	return crypto.NewKeyRing(unlockedKey)
}

// reencryptNodePassphrase decrypts a node passphrase with srcKR and re-encrypts
// it for dstKR, signing the plaintext passphrase with addrKR. The official
// clients regenerate both the ciphertext and the signature when moving a node.
func reencryptNodePassphrase(srcKR, dstKR, addrKR *crypto.KeyRing, armoredPassphrase string) (string, string, error) {
	message, err := crypto.NewPGPMessageFromArmored(armoredPassphrase)
	if err != nil {
		return "", "", err
	}
	plain, err := srcKR.Decrypt(message, nil, crypto.GetUnixTime())
	if err != nil {
		return "", "", err
	}
	return encryptWithSignature(dstKR, addrKR, plain.GetBinary())
}

// createFolder creates a new folder under parentLink and returns its link id.
func (d *ProtonDriveV2) createFolder(ctx context.Context, parentLink *proton.Link, folderName string) (string, error) {
	parentKR, err := d.getLinkKR(ctx, parentLink)
	if err != nil {
		return "", err
	}

	nodeKey, nodePassphrase, nodePassphraseSig, err := generateNodeKeys(parentKR, d.defaultAddrKR)
	if err != nil {
		return "", err
	}

	req := proton.CreateFolderReq{
		ParentLinkID:            parentLink.LinkID,
		NodeKey:                 nodeKey,
		NodePassphrase:          nodePassphrase,
		NodePassphraseSignature: nodePassphraseSig,
		SignatureAddress:        d.defaultAddrEmail,
	}
	if err := req.SetName(folderName, d.defaultAddrKR, parentKR); err != nil {
		return "", err
	}

	sigKR, err := d.getSignatureVerificationKeyring([]string{parentLink.SignatureEmail}, parentKR)
	if err != nil {
		return "", err
	}
	parentHashKey, err := parentLink.GetHashKey(parentKR, sigKR)
	if err != nil {
		return "", err
	}
	if err := req.SetHash(folderName, parentHashKey); err != nil {
		return "", err
	}

	newNodeKR, err := getKeyRingFromNodeKey(parentKR, d.defaultAddrKR, nodeKey, nodePassphrase, nodePassphraseSig)
	if err != nil {
		return "", err
	}
	if err := req.SetNodeHashKey(newNodeKR); err != nil {
		return "", err
	}

	resp, err := d.client.CreateFolder(ctx, d.mainShare.ShareID, req)
	if err != nil {
		return "", err
	}
	return resp.ID, nil
}

// renameCtxKey marks a move request that is really a rename (same parent).
type renameCtxKey struct{}

// moveLink moves srcLink under dstParentLink and renames it to dstName. When
// rename is true the transport is told to use the dedicated rename endpoint.
func (d *ProtonDriveV2) moveLink(ctx context.Context, srcLink, dstParentLink *proton.Link, dstName string, rename bool) error {
	if rename {
		ctx = context.WithValue(ctx, renameCtxKey{}, true)
	}
	dstParentKR, err := d.getLinkKR(ctx, dstParentLink)
	if err != nil {
		return err
	}

	req := proton.MoveLinkReq{
		ParentLinkID:     dstParentLink.LinkID,
		OriginalHash:     srcLink.Hash,
		SignatureAddress: d.defaultAddrEmail,
	}
	if err := req.SetName(dstName, d.defaultAddrKR, dstParentKR); err != nil {
		return err
	}

	sigKR, err := d.getSignatureVerificationKeyring([]string{dstParentLink.SignatureEmail}, dstParentKR)
	if err != nil {
		return err
	}
	dstHashKey, err := dstParentLink.GetHashKey(dstParentKR, sigKR)
	if err != nil {
		return err
	}
	if err := req.SetHash(dstName, dstHashKey); err != nil {
		return err
	}

	srcParentKR, err := d.getLinkKRByID(ctx, srcLink.ParentLinkID)
	if err != nil {
		return err
	}
	newPassphrase, newPassphraseSignature, err := reencryptNodePassphrase(srcParentKR, dstParentKR, d.defaultAddrKR, srcLink.NodePassphrase)
	if err != nil {
		return err
	}
	req.NodePassphrase = newPassphrase
	req.NodePassphraseSignature = newPassphraseSignature

	return d.client.MoveLink(ctx, d.mainShare.ShareID, srcLink.LinkID, req)
}

// trashLink moves a link to the Proton trash.
func (d *ProtonDriveV2) trashLink(ctx context.Context, link *proton.Link) error {
	if link.ParentLinkID == "" {
		return fmt.Errorf("cannot remove the root folder")
	}
	return d.client.TrashChildren(ctx, d.mainShare.ShareID, link.ParentLinkID, link.LinkID)
}

// uploadFile encrypts and uploads r under parentLink. When existID is set the
// upload publishes a new revision on the existing link (overwrite) instead of
// creating a new file.
func (d *ProtonDriveV2) uploadFile(ctx context.Context, parentLink *proton.Link, filename string, modTime time.Time, r io.Reader, existID string) (string, int64, error) {
	mimeType := mime.TypeByExtension(filepath.Ext(filename))
	if mimeType == "" {
		mimeType = "text/plain"
	}

	var (
		linkID     string
		revisionID string
		sessionKey *crypto.SessionKey
		nodeKR     *crypto.KeyRing
		err        error
	)

	if existID != "" {
		link, gerr := d.getLink(ctx, existID)
		if gerr != nil {
			return "", 0, gerr
		}
		linkID, revisionID, sessionKey, nodeKR, err = d.openFileRevision(ctx, link)
	} else {
		linkID, revisionID, sessionKey, nodeKR, err = d.createFileOrOverwrite(ctx, parentLink, filename, mimeType)
	}
	if err != nil {
		return "", 0, err
	}

	manifest, size, blockSizes, sha1Hex, err := d.uploadBlocks(ctx, sessionKey, nodeKR, r, linkID, revisionID)
	if err != nil {
		return "", 0, err
	}

	xattr := &proton.RevisionXAttrCommon{
		ModificationTime: modTime.Format("2006-01-02T15:04:05-0700"),
		Size:             size,
		BlockSizes:       blockSizes,
		Digests:          map[string]string{"SHA1": sha1Hex},
	}
	if err := d.commitRevision(ctx, nodeKR, xattr, manifest, linkID, revisionID); err != nil {
		return "", 0, err
	}
	return linkID, size, nil
}

// pendingBlock is an encrypted block waiting to be uploaded.
type pendingBlock struct {
	info proton.BlockUploadInfo
	data []byte
}

// uploadBlocks reads r in 4 MiB plaintext blocks, encrypts and signs each block,
// uploads them in batches and returns the data needed to commit the revision.
func (d *ProtonDriveV2) uploadBlocks(ctx context.Context, sessionKey *crypto.SessionKey, nodeKR *crypto.KeyRing, r io.Reader, linkID, revisionID string) ([]byte, int64, []int64, string, error) {
	if sessionKey == nil || nodeKR == nil {
		return nil, 0, nil, "", fmt.Errorf("missing session key or node keyring")
	}

	pending := make([]pendingBlock, 0, uploadBatchSize)
	manifest := make([]byte, 0)
	blockSizes := make([]int64, 0)
	digest := sha1.New()
	total := int64(0)

	flush := func() error {
		if len(pending) == 0 {
			return nil
		}

		infos := make([]proton.BlockUploadInfo, len(pending))
		for i := range pending {
			infos[i] = pending[i].info
		}

		uploads, err := d.client.RequestBlockUpload(ctx, proton.BlockUploadReq{
			AddressID:  d.mainShare.AddressID,
			ShareID:    d.mainShare.ShareID,
			LinkID:     linkID,
			RevisionID: revisionID,
			BlockList:  infos,
		})
		if err != nil {
			return err
		}
		if len(uploads) != len(pending) {
			return fmt.Errorf("proton returned %d block upload URLs for %d blocks", len(uploads), len(pending))
		}
		for i := range uploads {
			if err := d.client.UploadBlock(ctx, uploads[i].BareURL, uploads[i].Token, bytes.NewReader(pending[i].data)); err != nil {
				return err
			}
		}

		pending = pending[:0]
		return nil
	}

	for index := 1; ; index++ {
		buf := make([]byte, uploadBlockSize)
		n, readErr := io.ReadFull(r, buf)
		if readErr != nil {
			if readErr != io.EOF && readErr != io.ErrUnexpectedEOF {
				return nil, 0, nil, "", readErr
			}
			if n == 0 {
				break
			}
		}
		buf = buf[:n]

		total += int64(n)
		blockSizes = append(blockSizes, int64(n))
		digest.Write(buf)

		plain := crypto.NewPlainMessage(buf)
		encData, err := sessionKey.Encrypt(plain)
		if err != nil {
			return nil, 0, nil, "", err
		}
		encSig, err := d.defaultAddrKR.SignDetachedEncrypted(plain, nodeKR)
		if err != nil {
			return nil, 0, nil, "", err
		}
		encSigArm, err := encSig.GetArmored()
		if err != nil {
			return nil, 0, nil, "", err
		}

		hash := sha256.Sum256(encData)
		manifest = append(manifest, hash[:]...)
		pending = append(pending, pendingBlock{
			info: proton.BlockUploadInfo{
				Index:        index,
				Size:         int64(len(encData)),
				EncSignature: encSigArm,
				Hash:         base64.StdEncoding.EncodeToString(hash[:]),
			},
			data: encData,
		})
		if len(pending) >= uploadBatchSize {
			if err := flush(); err != nil {
				return nil, 0, nil, "", err
			}
		}

		if readErr != nil {
			break
		}
	}

	if err := flush(); err != nil {
		return nil, 0, nil, "", err
	}
	return manifest, total, blockSizes, hex.EncodeToString(digest.Sum(nil)), nil
}

// commitRevision publishes the uploaded blocks as a new active revision.
func (d *ProtonDriveV2) commitRevision(ctx context.Context, nodeKR *crypto.KeyRing, xattr *proton.RevisionXAttrCommon, manifest []byte, linkID, revisionID string) error {
	signature, err := d.defaultAddrKR.SignDetached(crypto.NewPlainMessage(manifest))
	if err != nil {
		return err
	}
	signatureArm, err := signature.GetArmored()
	if err != nil {
		return err
	}

	req := proton.CommitRevisionReq{
		ManifestSignature: signatureArm,
		SignatureAddress:  d.defaultAddrEmail,
	}
	if err := req.SetEncXAttrString(d.defaultAddrKR, nodeKR, xattr); err != nil {
		return err
	}
	return d.client.CommitRevision(ctx, d.mainShare.ShareID, linkID, revisionID, req)
}

// newFileRequest builds a CreateFileReq for a brand new file, together with the
// node keyring and the content session key required to encrypt its blocks.
func (d *ProtonDriveV2) newFileRequest(ctx context.Context, parentLink *proton.Link, filename, mimeType string) (proton.CreateFileReq, *crypto.KeyRing, *crypto.SessionKey, error) {
	parentKR, err := d.getLinkKR(ctx, parentLink)
	if err != nil {
		return proton.CreateFileReq{}, nil, nil, err
	}

	nodeKey, nodePassphrase, nodePassphraseSig, err := generateNodeKeys(parentKR, d.defaultAddrKR)
	if err != nil {
		return proton.CreateFileReq{}, nil, nil, err
	}

	req := proton.CreateFileReq{
		ParentLinkID:            parentLink.LinkID,
		MIMEType:                mimeType,
		NodeKey:                 nodeKey,
		NodePassphrase:          nodePassphrase,
		NodePassphraseSignature: nodePassphraseSig,
		SignatureAddress:        d.defaultAddrEmail,
	}
	if err := req.SetName(filename, d.defaultAddrKR, parentKR); err != nil {
		return proton.CreateFileReq{}, nil, nil, err
	}

	sigKR, err := d.getSignatureVerificationKeyring([]string{parentLink.SignatureEmail}, parentKR)
	if err != nil {
		return proton.CreateFileReq{}, nil, nil, err
	}
	parentHashKey, err := parentLink.GetHashKey(parentKR, sigKR)
	if err != nil {
		return proton.CreateFileReq{}, nil, nil, err
	}
	if err := req.SetHash(filename, parentHashKey); err != nil {
		return proton.CreateFileReq{}, nil, nil, err
	}

	nodeKR, err := getKeyRingFromNodeKey(parentKR, d.defaultAddrKR, nodeKey, nodePassphrase, nodePassphraseSig)
	if err != nil {
		return proton.CreateFileReq{}, nil, nil, err
	}
	sessionKey, err := req.SetContentKeyPacketAndSignature(nodeKR)
	if err != nil {
		return proton.CreateFileReq{}, nil, nil, err
	}
	return req, nodeKR, sessionKey, nil
}

// openFileRevision starts a new (draft) revision on an existing file link and
// returns the keys needed to upload its blocks.
func (d *ProtonDriveV2) openFileRevision(ctx context.Context, link *proton.Link) (string, string, *crypto.SessionKey, *crypto.KeyRing, error) {
	if link.Type != proton.LinkTypeFile {
		return "", "", nil, nil, fmt.Errorf("cannot overwrite a folder")
	}

	parentKR, err := d.getLinkKRByID(ctx, link.ParentLinkID)
	if err != nil {
		return "", "", nil, nil, err
	}
	sigKR, err := d.getSignatureVerificationKeyring([]string{link.SignatureEmail})
	if err != nil {
		return "", "", nil, nil, err
	}
	nodeKR, err := link.GetKeyRing(parentKR, sigKR)
	if err != nil {
		return "", "", nil, nil, err
	}
	sessionKey, err := link.GetSessionKey(nodeKR)
	if err != nil {
		return "", "", nil, nil, err
	}
	revision, err := d.client.CreateRevision(ctx, d.mainShare.ShareID, link.LinkID)
	if err != nil {
		return "", "", nil, nil, err
	}
	return link.LinkID, revision.ID, sessionKey, nodeKR, nil
}

// createFileOrOverwrite creates a new file. If a link with the same name already
// exists it is reused: a leftover draft is deleted and recreated, while an
// active file is overwritten with a new revision. This mirrors the official
// clients and recovers from interrupted uploads.
func (d *ProtonDriveV2) createFileOrOverwrite(ctx context.Context, parentLink *proton.Link, filename, mimeType string) (string, string, *crypto.SessionKey, *crypto.KeyRing, error) {
	req, nodeKR, sessionKey, err := d.newFileRequest(ctx, parentLink, filename, mimeType)
	if err != nil {
		return "", "", nil, nil, err
	}

	resp, err := d.client.CreateFile(ctx, d.mainShare.ShareID, req)
	if err == nil {
		return resp.ID, resp.RevisionID, sessionKey, nodeKR, nil
	}
	if err != proton.ErrFileNameExist {
		return "", "", nil, nil, err
	}

	existing, err := d.findChildByName(ctx, parentLink, filename)
	if err != nil {
		return "", "", nil, nil, err
	}
	if existing == nil {
		return "", "", nil, nil, fmt.Errorf("a file named %q already exists", filename)
	}

	if existing.State == proton.LinkStateDraft {
		// An earlier upload left a draft link behind; drop it (without trash)
		// and recreate the file from scratch.
		if err := d.client.DeleteChildren(ctx, d.mainShare.ShareID, parentLink.LinkID, existing.LinkID); err != nil {
			return "", "", nil, nil, err
		}
		req, nodeKR, sessionKey, err = d.newFileRequest(ctx, parentLink, filename, mimeType)
		if err != nil {
			return "", "", nil, nil, err
		}
		resp, err = d.client.CreateFile(ctx, d.mainShare.ShareID, req)
		if err != nil {
			return "", "", nil, nil, err
		}
		return resp.ID, resp.RevisionID, sessionKey, nodeKR, nil
	}

	return d.openFileRevision(ctx, existing)
}

// findChildByName returns the child file link (active or draft) whose decrypted
// name matches name inside parentLink.
func (d *ProtonDriveV2) findChildByName(ctx context.Context, parentLink *proton.Link, name string) (*proton.Link, error) {
	parentKR, err := d.getLinkKR(ctx, parentLink)
	if err != nil {
		return nil, err
	}

	children, err := d.client.ListChildren(ctx, d.mainShare.ShareID, parentLink.LinkID, true)
	if err != nil {
		return nil, err
	}

	for i := range children {
		child := children[i]
		if child.Type != proton.LinkTypeFile {
			continue
		}
		if child.State != proton.LinkStateActive && child.State != proton.LinkStateDraft {
			continue
		}
		sigKR, err := d.getSignatureVerificationKeyring([]string{child.NameSignatureEmail, child.SignatureEmail}, parentKR)
		if err != nil {
			return nil, err
		}
		childName, err := child.GetName(parentKR, sigKR)
		if err != nil {
			continue
		}
		if childName == name {
			return &children[i], nil
		}
	}
	return nil, nil
}

// apiIDs returns the main share/volume ids used to upgrade deprecated API
// endpoints. It uses its own lock so it can be called from the HTTP transport
// while Init holds d.mu.
func (d *ProtonDriveV2) apiIDs() (string, string) {
	d.apiMu.RLock()
	defer d.apiMu.RUnlock()
	return d.apiShareID, d.apiVolumeID
}

// driveAPITransport upgrades the deprecated move endpoint used by
// go-proton-api to the drive/v2 endpoints used by the current Proton clients.
//
// Move:  PUT /drive/shares/{shareID}/links/{linkID}/move  (SignatureAddress)
//
//	-> PUT /drive/v2/volumes/{volumeID}/links/{linkID}/move
//
// Rename: same call with the rename context marker
//
//	-> PUT /drive/v2/volumes/{volumeID}/links/{linkID}/rename
//
// The old endpoint answers with "Code 2000: this value cannot be empty". The
// v2 move body additionally needs NameSignatureEmail and an explicit null
// ContentHash; for nodes created by the current user it must omit
// SignatureEmail and NodePassphraseSignature (matching the official clients).
type driveAPITransport struct {
	base http.RoundTripper
	d    *ProtonDriveV2
}

func (t *driveAPITransport) RoundTrip(req *http.Request) (*http.Response, error) {
	if t.base == nil {
		t.base = http.DefaultTransport
	}
	if t.d == nil || req == nil || req.URL == nil || req.Body == nil {
		return t.base.RoundTrip(req)
	}

	shareID, volumeID := t.d.apiIDs()
	if shareID == "" || volumeID == "" {
		return t.base.RoundTrip(req)
	}

	prefix := "/api/drive/shares/" + shareID + "/links/"
	if !strings.HasPrefix(req.URL.Path, prefix) || !strings.HasSuffix(req.URL.Path, "/move") {
		return t.base.RoundTrip(req)
	}

	linkID := strings.TrimSuffix(strings.TrimPrefix(req.URL.Path, prefix), "/move")
	if linkID == "" || strings.Contains(linkID, "/") {
		return t.base.RoundTrip(req)
	}

	body, err := io.ReadAll(req.Body)
	if err != nil {
		return t.base.RoundTrip(req)
	}
	_ = req.Body.Close()

	var newBody, newPath string
	if req.Context().Value(renameCtxKey{}) != nil {
		newBody = upgradeRenameBody(string(body))
		newPath = "/api/drive/v2/volumes/" + volumeID + "/links/" + linkID + "/rename"
	} else {
		newBody = upgradeMoveBody(string(body))
		newPath = "/api/drive/v2/volumes/" + volumeID + "/links/" + linkID + "/move"
	}

	return t.base.RoundTrip(t.newRequest(req, newPath, newBody))
}

// newRequest clones req with a new path/body and the web client headers that the
// drive/v2 API expects.
func (t *driveAPITransport) newRequest(req *http.Request, path, body string) *http.Request {
	clone := req.Clone(req.Context())
	clone.URL.Path = path
	clone.URL.RawPath = ""
	clone.Body = io.NopCloser(strings.NewReader(body))
	clone.ContentLength = int64(len(body))
	clone.Header.Set("Content-Length", strconv.Itoa(len(body)))
	clone.Header.Set("x-pm-appversion", v2AppVersion)
	clone.Header.Set("User-Agent", v2UserAgent)
	clone.Header.Set("Accept", "application/vnd.protonmail.v1+json")
	if v2SDKVersion != "" {
		clone.Header.Set("x-pm-drive-sdk-version", v2SDKVersion)
	}
	return clone
}

// upgradeRenameBody turns a MoveLinkReq body into the drive/v2 rename request:
// only Name, NameSignatureEmail, Hash and OriginalHash are kept.
func upgradeRenameBody(body string) string {
	var in map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &in); err != nil {
		return body
	}

	email, ok := in["SignatureAddress"]
	if !ok {
		email = json.RawMessage(`""`)
	}

	out := map[string]json.RawMessage{
		"Name":               in["Name"],
		"NameSignatureEmail": email,
		"Hash":               in["Hash"],
		"OriginalHash":       in["OriginalHash"],
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return body
	}
	return string(encoded)
}

// upgradeMoveBody turns a MoveLinkReq body into the drive/v2 move request. The
// v2 endpoint expects NameSignatureEmail and an explicit null ContentHash, and -
// for nodes whose key was created by the current user - no node passphrase
// signature or signature email (which is exactly what the official clients send).
func upgradeMoveBody(body string) string {
	var in map[string]json.RawMessage
	if err := json.Unmarshal([]byte(body), &in); err != nil {
		return body
	}

	out := map[string]json.RawMessage{
		"ParentLinkID":       in["ParentLinkID"],
		"NodePassphrase":     in["NodePassphrase"],
		"Name":               in["Name"],
		"NameSignatureEmail": in["SignatureAddress"],
		"Hash":               in["Hash"],
		"OriginalHash":       in["OriginalHash"],
		"ContentHash":        json.RawMessage("null"),
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return body
	}
	return string(encoded)
}
