package cryptfiles

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/go-resty/resty/v2"
)

// ensureUMK returns the unlocked user master key, loading it on demand.
func (d *CryptFiles) ensureUMK(ctx context.Context) ([]byte, error) {
	d.mu.RLock()
	umk := d.umk
	d.mu.RUnlock()
	if umk != nil {
		return umk, nil
	}
	if err := d.loadMasterKey(ctx); err != nil {
		return nil, err
	}
	d.mu.RLock()
	umk = d.umk
	d.mu.RUnlock()
	if umk == nil {
		return nil, fmt.Errorf("cryptfiles: master key is unavailable")
	}
	return umk, nil
}

// parentFolderID maps an OpenList directory object to a cryptfiles folder id.
// The account root is represented as nil because the API uses a null folder_id.
func parentFolderID(dir model.Obj) *string {
	if dir == nil {
		return nil
	}
	id := strings.TrimSpace(dir.GetID())
	if id == "" || id == rootID {
		return nil
	}
	return &id
}

// deleteChecked issues a DELETE and reports a failure when the API answers with
// success=false.
func (d *CryptFiles) deleteChecked(ctx context.Context, endpoint string) error {
	var resp apiSuccessResp
	if _, err := d.request(ctx, http.MethodDelete, endpoint, func(r *resty.Request) {
		r.SetResult(&resp)
	}); err != nil {
		return err
	}
	if !resp.Success && strings.TrimSpace(resp.Message) != "" {
		return fmt.Errorf("cryptfiles: delete %s failed: %s", endpoint, strings.TrimSpace(resp.Message))
	}
	return nil
}

// MakeDir creates a folder. cryptfiles stores folder names end-to-end encrypted,
// so the name is sealed with the UMK before it is sent.
func (d *CryptFiles) MakeDir(ctx context.Context, parentDir model.Obj, dirName string) error {
	name := strings.TrimSpace(dirName)
	if name == "" {
		return fmt.Errorf("cryptfiles: folder name is empty")
	}
	umk, err := d.ensureUMK(ctx)
	if err != nil {
		return err
	}
	sealed, err := sealFolderName(name, umk)
	if err != nil {
		return err
	}
	body := map[string]any{"name": sealed}
	if parent := parentFolderID(parentDir); parent != nil {
		body["parent_folder_id"] = *parent
	}
	var resp apiFolderResp
	if _, err := d.request(ctx, http.MethodPost, "/folders", func(r *resty.Request) {
		r.SetBody(body)
		r.SetResult(&resp)
	}); err != nil {
		return err
	}
	if !resp.Success {
		return fmt.Errorf("cryptfiles: create folder failed: %s", strings.TrimSpace(resp.Message))
	}
	return d.loadFolders(ctx)
}

// Remove deletes a file or a folder. Deleting a file also drops its cached key
// fragment; the stored fragment itself is left untouched because the API has no
// endpoint to delete it.
func (d *CryptFiles) Remove(ctx context.Context, obj model.Obj) error {
	if obj == nil {
		return fmt.Errorf("cryptfiles: remove: nil object")
	}
	id := strings.TrimSpace(obj.GetID())
	if id == "" {
		return fmt.Errorf("cryptfiles: remove: missing object id")
	}
	if obj.IsDir() {
		if err := d.deleteChecked(ctx, "/folders/"+id); err != nil {
			return err
		}
		return d.loadFolders(ctx)
	}
	if err := d.deleteChecked(ctx, "/files/"+id); err != nil {
		return err
	}
	d.mu.Lock()
	delete(d.fragments, id)
	d.mu.Unlock()
	return nil
}

// Copy is not supported: the public API exposes no server-side copy endpoint.
func (d *CryptFiles) Copy(ctx context.Context, srcObj, dstDir model.Obj) error {
	return errs.NotSupport
}

// getRawFileKey fetches the stored (still encrypted) key fragment of one file.
// The service has no single-fragment GET, so the full list is requested.
func (d *CryptFiles) getRawFileKey(ctx context.Context, fileID string) (fileKey, error) {
	var resp fileKeysResp
	if _, err := d.request(ctx, http.MethodGet, "/sync/file-keys", func(r *resty.Request) {
		r.SetResult(&resp)
	}); err != nil {
		return fileKey{}, err
	}
	if !resp.Success {
		return fileKey{}, fmt.Errorf("cryptfiles: list file keys failed: %s", strings.TrimSpace(resp.Message))
	}
	entry, ok := resp.Keys[fileID]
	if !ok {
		return fileKey{}, fmt.Errorf("cryptfiles: no key fragment for file %s", fileID)
	}
	return entry, nil
}

// renameFragmentPayload rewrites the "filename" of a decoded fragment JSON while
// preserving every other field, including ones this driver does not model, so a
// newer fragment version is not silently downgraded (v1 vs v2, mtime, sha256, …).
func renameFragmentPayload(plain []byte, newName string) ([]byte, error) {
	meta := map[string]any{}
	if err := json.Unmarshal(plain, &meta); err != nil {
		return nil, fmt.Errorf("cryptfiles: bad fragment payload: %w", err)
	}
	meta["filename"] = newName
	return json.Marshal(meta)
}

// renameFile rewrites the file's key fragment because the name lives only there.
func (d *CryptFiles) renameFile(ctx context.Context, fileID, newName string) error {
	umk, err := d.ensureUMK(ctx)
	if err != nil {
		return err
	}
	entry, err := d.getRawFileKey(ctx, fileID)
	if err != nil {
		return err
	}
	ct, err := decodeB64(entry.EncryptedFragment)
	if err != nil {
		return fmt.Errorf("cryptfiles: bad encrypted_fragment for %s: %w", fileID, err)
	}
	nonce, err := decodeB64(entry.FragmentNonce)
	if err != nil {
		return fmt.Errorf("cryptfiles: bad fragment_nonce for %s: %w", fileID, err)
	}
	plain, err := openKeyFragment(ct, nonce, umk)
	if err != nil {
		return fmt.Errorf("cryptfiles: cannot open the fragment for %s: %w", fileID, err)
	}
	updated, err := renameFragmentPayload(plain, newName)
	if err != nil {
		return err
	}
	enc, newNonce, err := sealKeyFragment(updated, umk)
	if err != nil {
		return err
	}
	var resp apiSuccessResp
	if _, err := d.request(ctx, http.MethodPost, "/sync/file-keys/"+fileID, func(r *resty.Request) {
		r.SetBody(keyFragmentReq{
			EncryptedFragment: encodeB64(enc),
			FragmentNonce:     encodeB64(newNonce),
		})
		r.SetResult(&resp)
	}); err != nil {
		return err
	}
	if !resp.Success && strings.TrimSpace(resp.Message) != "" {
		return fmt.Errorf("cryptfiles: store key fragment failed: %s", strings.TrimSpace(resp.Message))
	}
	d.mu.Lock()
	if cur, ok := d.fragments[fileID]; ok {
		cur.Filename = newName
		d.fragments[fileID] = cur
	}
	d.mu.Unlock()
	return nil
}

// renameFolder renames a folder; the new name is sealed with the UMK.
func (d *CryptFiles) renameFolder(ctx context.Context, folderID, newName string) error {
	umk, err := d.ensureUMK(ctx)
	if err != nil {
		return err
	}
	sealed, err := sealFolderName(newName, umk)
	if err != nil {
		return err
	}
	var resp apiFolderResp
	if _, err := d.request(ctx, http.MethodPatch, "/folders/"+folderID, func(r *resty.Request) {
		r.SetBody(map[string]any{"name": sealed})
		r.SetResult(&resp)
	}); err != nil {
		return err
	}
	if !resp.Success && strings.TrimSpace(resp.Message) != "" {
		return fmt.Errorf("cryptfiles: rename folder failed: %s", strings.TrimSpace(resp.Message))
	}
	return d.loadFolders(ctx)
}

// Rename renames a file or a folder.
func (d *CryptFiles) Rename(ctx context.Context, srcObj model.Obj, newName string) error {
	if srcObj == nil {
		return fmt.Errorf("cryptfiles: rename: nil object")
	}
	id := strings.TrimSpace(srcObj.GetID())
	if id == "" {
		return fmt.Errorf("cryptfiles: rename: missing object id")
	}
	name := strings.TrimSpace(newName)
	if name == "" {
		return fmt.Errorf("cryptfiles: rename: empty name")
	}
	if srcObj.IsDir() {
		return d.renameFolder(ctx, id, name)
	}
	return d.renameFile(ctx, id, name)
}

// moveBody builds the PATCH body of a move: the destination folder is null for
// the account root and a folder uuid otherwise.
func moveBody(key string, dst model.Obj) map[string]any {
	if parent := parentFolderID(dst); parent != nil {
		return map[string]any{key: *parent}
	}
	return map[string]any{key: nil}
}

// moveFile relocates a file. Its name lives in the key fragment, so only the
// folder assignment changes.
func (d *CryptFiles) moveFile(ctx context.Context, fileID string, dstDir model.Obj) error {
	var resp apiFileResp
	if _, err := d.request(ctx, http.MethodPatch, "/files/"+fileID, func(r *resty.Request) {
		r.SetBody(moveBody("folder_id", dstDir))
		r.SetResult(&resp)
	}); err != nil {
		return err
	}
	if !resp.Success && strings.TrimSpace(resp.Message) != "" {
		return fmt.Errorf("cryptfiles: move file failed: %s", strings.TrimSpace(resp.Message))
	}
	return nil
}

// moveFolder relocates a folder by re-parenting it.
func (d *CryptFiles) moveFolder(ctx context.Context, folderID string, dstDir model.Obj) error {
	var resp apiFolderResp
	if _, err := d.request(ctx, http.MethodPatch, "/folders/"+folderID, func(r *resty.Request) {
		r.SetBody(moveBody("parent_folder_id", dstDir))
		r.SetResult(&resp)
	}); err != nil {
		return err
	}
	if !resp.Success && strings.TrimSpace(resp.Message) != "" {
		return fmt.Errorf("cryptfiles: move folder failed: %s", strings.TrimSpace(resp.Message))
	}
	return d.loadFolders(ctx)
}

// Move moves a file or a folder into dstDir.
func (d *CryptFiles) Move(ctx context.Context, srcObj, dstDir model.Obj) error {
	if srcObj == nil {
		return fmt.Errorf("cryptfiles: move: nil source")
	}
	id := strings.TrimSpace(srcObj.GetID())
	if id == "" {
		return fmt.Errorf("cryptfiles: move: missing source id")
	}
	if dstDir != nil && srcObj.IsDir() && strings.TrimSpace(dstDir.GetID()) == id {
		return fmt.Errorf("cryptfiles: move: a folder cannot be moved into itself")
	}
	if srcObj.IsDir() {
		return d.moveFolder(ctx, id, dstDir)
	}
	return d.moveFile(ctx, id, dstDir)
}

var (
	_ driver.Mkdir  = (*CryptFiles)(nil)
	_ driver.Remove = (*CryptFiles)(nil)
	_ driver.Copy   = (*CryptFiles)(nil)
	_ driver.Rename = (*CryptFiles)(nil)
	_ driver.Move   = (*CryptFiles)(nil)
)
