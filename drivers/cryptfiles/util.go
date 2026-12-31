package cryptfiles

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/OpenListTeam/OpenList/v4/drivers/base"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/net"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
	"github.com/go-resty/resty/v2"
)

func (d *CryptFiles) apiBase() string {
	if s := strings.TrimSpace(d.APIBaseURL); s != "" {
		return strings.TrimRight(s, "/")
	}
	return defaultAPIBase
}

func (d *CryptFiles) userAgent() string {
	if s := strings.TrimSpace(d.UserAgent); s != "" {
		return s
	}
	return defaultUserAgent
}

func (d *CryptFiles) apiURL(endpoint string) string {
	if !strings.HasPrefix(endpoint, "/") {
		endpoint = "/" + endpoint
	}
	return d.apiBase() + endpoint
}

// httpStatusError carries the HTTP status so retry decisions can treat 4xx as
// permanent and 5xx/429 as transient.
type httpStatusError struct {
	status int
	msg    string
}

func (e *httpStatusError) Error() string { return e.msg }

// quietLogger discards resty's internal logs (e.g. retry warnings); the driver
// surfaces errors through return values instead.
type quietLogger struct{}

func (quietLogger) Errorf(string, ...interface{}) {}
func (quietLogger) Warnf(string, ...interface{})  {}
func (quietLogger) Debugf(string, ...interface{}) {}

// ensureClient lazily builds a resty client mirroring base.RestyClient (proxy,
// TLS, timeout) but with resty's automatic retry DISABLED. Resty's built-in
// retry would retry context-canceled requests and print a WARN/ERROR per
// attempt, which is exactly the noise seen when a client aborts a range.
func (d *CryptFiles) ensureClient() *resty.Client {
	if d.client != nil {
		return d.client
	}
	c := resty.New().
		SetHeader("user-agent", d.userAgent()).
		SetRetryCount(0).
		SetTimeout(base.DefaultTimeout).
		SetLogger(quietLogger{})
	if conf.Conf != nil {
		c.SetTLSClientConfig(&tls.Config{InsecureSkipVerify: conf.Conf.TlsInsecureSkipVerify})
	}
	net.SetRestyProxyIfConfigured(c)
	d.client = c
	return c
}

func (d *CryptFiles) newRequest(ctx context.Context) *resty.Request {
	return d.ensureClient().R().
		SetContext(ctx).
		SetHeader("Accept", "application/json").
		SetHeader("Authorization", "Bearer "+strings.TrimSpace(d.APIToken)).
		SetHeader("User-Agent", d.userAgent())
}

func (d *CryptFiles) request(ctx context.Context, method, endpoint string, cb base.ReqCallback) (*resty.Response, error) {
	req := d.newRequest(ctx)
	if cb != nil {
		cb(req)
	}
	res, err := req.Execute(method, d.apiURL(endpoint))
	if err != nil {
		return nil, err
	}
	if res.IsError() {
		return res, &httpStatusError{
			status: res.StatusCode(),
			msg:    fmt.Sprintf("cryptfiles: %s %s -> HTTP %d: %s", method, endpoint, res.StatusCode(), strings.TrimSpace(res.String())),
		}
	}
	return res, nil
}

// loadMasterKey fetches the wrapped user master key (UMK) and unlocks it with
// the account password (= master password).
func (d *CryptFiles) loadMasterKey(ctx context.Context) error {
	var resp masterKeyResp
	if _, err := d.request(ctx, http.MethodGet, "/sync/user/master-key", func(r *resty.Request) {
		r.SetResult(&resp)
	}); err != nil {
		return err
	}
	if !resp.Success {
		return fmt.Errorf("cryptfiles: master key unavailable: %s", strings.TrimSpace(resp.Message))
	}
	ct, err := decodeB64(resp.EncryptedMasterKey)
	if err != nil {
		return fmt.Errorf("cryptfiles: bad encrypted_master_key: %w", err)
	}
	salt, err := decodeB64(resp.MasterKeySalt)
	if err != nil {
		return fmt.Errorf("cryptfiles: bad master_key_salt: %w", err)
	}
	nonce, err := decodeB64(resp.MasterKeyNonce)
	if err != nil {
		return fmt.Errorf("cryptfiles: bad master_key_nonce: %w", err)
	}
	wrapKey := generichash256(append([]byte(d.AccountPassword), salt...))
	umk, err := secretboxOpen(ct, nonce, wrapKey)
	if err != nil {
		return fmt.Errorf("cryptfiles: cannot unlock the master key (check account_password): %w", err)
	}
	if len(umk) != dekSize {
		return fmt.Errorf("cryptfiles: unexpected master key length %d", len(umk))
	}
	d.mu.Lock()
	d.umk = umk
	d.mu.Unlock()
	return nil
}

// loadFolders refreshes the flat folder tree used for directory listing.
func (d *CryptFiles) loadFolders(ctx context.Context) error {
	var resp foldersResp
	if _, err := d.request(ctx, http.MethodGet, "/folders", func(r *resty.Request) {
		r.SetQueryParam("format", "flat")
		r.SetResult(&resp)
	}); err != nil {
		return err
	}
	if !resp.Success {
		return fmt.Errorf("cryptfiles: /folders failed: %s", strings.TrimSpace(resp.Message))
	}
	folders := make(map[string]*apiFolder, len(resp.Data))
	for i := range resp.Data {
		f := resp.Data[i]
		folders[f.ID] = &f
	}
	d.mu.Lock()
	d.folders = folders
	d.mu.Unlock()
	return nil
}

// listFileKeys returns the key fragments stored in one folder. Fragments are the
// source of truth for file names and keys because cryptfiles stores names only
// encrypted (E2EE).
func (d *CryptFiles) listFileKeys(ctx context.Context, folderID string) ([]fileKey, error) {
	folderParam := folderID
	if strings.TrimSpace(folderParam) == "" {
		folderParam = rootID
	}
	var out []fileKey
	cursor := ""
	for i := 0; i < 1000; i++ {
		var resp fileKeysResp
		if _, err := d.request(ctx, http.MethodGet, "/sync/file-keys", func(r *resty.Request) {
			r.SetQueryParam("limit", "1000")
			r.SetQueryParam("folder_id", folderParam)
			if cursor != "" {
				r.SetQueryParam("cursor", cursor)
			}
			r.SetResult(&resp)
		}); err != nil {
			return nil, err
		}
		if !resp.Success {
			return nil, fmt.Errorf("cryptfiles: list file keys failed: %s", strings.TrimSpace(resp.Message))
		}
		for _, k := range resp.Keys {
			out = append(out, k)
		}
		if resp.HasMore && resp.NextCursor != "" && resp.NextCursor != cursor {
			cursor = resp.NextCursor
			continue
		}
		break
	}
	return out, nil
}

// getFragment returns the decrypted fragment of a file, using the in-memory
// cache first and falling back to fetching the full key list.
func (d *CryptFiles) getFragment(ctx context.Context, fileID string) (fragmentMeta, error) {
	d.mu.RLock()
	meta, ok := d.fragments[fileID]
	hasUMK := d.umk != nil
	d.mu.RUnlock()
	if ok {
		return meta, nil
	}
	if !hasUMK {
		if err := d.loadMasterKey(ctx); err != nil {
			return fragmentMeta{}, err
		}
	}

	var resp fileKeysResp
	if _, err := d.request(ctx, http.MethodGet, "/sync/file-keys", func(r *resty.Request) {
		r.SetResult(&resp)
	}); err != nil {
		return fragmentMeta{}, err
	}
	if !resp.Success {
		return fragmentMeta{}, fmt.Errorf("cryptfiles: list file keys failed: %s", strings.TrimSpace(resp.Message))
	}

	d.mu.Lock()
	for id, entry := range resp.Keys {
		if m, err := d.decryptFragment(entry); err == nil {
			d.fragments[id] = m
		}
	}
	meta, ok = d.fragments[fileID]
	d.mu.Unlock()
	if !ok {
		return fragmentMeta{}, fmt.Errorf("cryptfiles: no key fragment for file %s (cannot decrypt)", fileID)
	}
	return meta, nil
}

// rememberFragment decrypts an entry and caches it. Callers must hold no lock.
func (d *CryptFiles) rememberFragment(entry fileKey) (fragmentMeta, error) {
	meta, err := d.decryptFragment(entry)
	if err != nil {
		return meta, err
	}
	d.mu.Lock()
	if d.fragments == nil {
		d.fragments = make(map[string]fragmentMeta)
	}
	d.fragments[entry.FileID] = meta
	d.mu.Unlock()
	return meta, nil
}

func (d *CryptFiles) decryptFragment(entry fileKey) (fragmentMeta, error) {
	var meta fragmentMeta
	ct, err := decodeB64(entry.EncryptedFragment)
	if err != nil {
		return meta, err
	}
	nonce, err := decodeB64(entry.FragmentNonce)
	if err != nil {
		return meta, err
	}
	d.mu.RLock()
	umk := d.umk
	d.mu.RUnlock()
	if umk == nil {
		return meta, fmt.Errorf("cryptfiles: master key not loaded")
	}
	plain, err := secretboxOpen(ct, nonce, umk)
	if err != nil {
		return meta, err
	}
	if err := json.Unmarshal(plain, &meta); err != nil {
		return meta, fmt.Errorf("cryptfiles: bad fragment payload: %w", err)
	}
	return meta, nil
}

func folderParentKey(f *apiFolder) string {
	if f.ParentFolderID == nil || strings.TrimSpace(*f.ParentFolderID) == "" {
		return rootID
	}
	return *f.ParentFolderID
}

// folderName returns the plaintext folder name. cryptfiles stores folder names
// end-to-end encrypted as base64(nonce || secretbox(name, UMK)); when the UMK is
// unavailable or the value is not a sealed name (legacy/plaintext), the raw
// value is returned unchanged.
func (d *CryptFiles) folderName(f *apiFolder) string {
	raw := strings.TrimSpace(f.Name)
	if raw == "" {
		return f.ID
	}
	d.mu.RLock()
	umk := d.umk
	d.mu.RUnlock()
	if umk == nil {
		return raw
	}
	if decoded, err := openFolderName(raw, umk); err == nil && decoded != "" {
		return decoded
	}
	return raw
}

func joinObjPath(parent, name string) string {
	if parent == "" || parent == "/" {
		return "/" + name
	}
	return strings.TrimRight(parent, "/") + "/" + name
}

func parseAPITime(s string) time.Time {
	s = strings.TrimSpace(s)
	if s == "" {
		return time.Time{}
	}
	if t, err := time.Parse(time.RFC3339, s); err == nil {
		return t
	}
	return time.Time{}
}

func (d *CryptFiles) folderToObj(f *apiFolder, parentPath string) model.Obj {
	name := d.folderName(f)
	return &model.Object{
		ID:       f.ID,
		Path:     joinObjPath(parentPath, name),
		Name:     name,
		IsFolder: true,
		Modified: parseAPITime(f.UpdatedAt),
	}
}

func (d *CryptFiles) fileToObj(entry fileKey, meta fragmentMeta, parentPath string) model.Obj {
	name := strings.TrimSpace(meta.Filename)
	if name == "" {
		name = entry.FileID
	}
	obj := &model.Object{
		ID:       entry.FileID,
		Path:     joinObjPath(parentPath, name),
		Name:     name,
		Size:     meta.Size,
		IsFolder: false,
	}
	if meta.Mtime > 0 {
		obj.Modified = time.UnixMilli(meta.Mtime)
	} else {
		obj.Modified = parseAPITime(entry.UpdatedAt)
	}
	if meta.SHA256 != "" {
		obj.HashInfo = utils.NewHashInfo(utils.SHA256, meta.SHA256)
	}
	return obj
}
