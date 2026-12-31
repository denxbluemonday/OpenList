package mega_v2

// Public-link mode (public_url): list and stream a MEGA public share without
// any account. The MEGA API is called anonymously and the file keys are derived
// from the share key embedded in the link:
//
//   - folder link (https://mega.nz/folder/<handle>#<key>): <key> decodes to a
//     16-byte AES-128 share key. POST /cs?id=<rand>&n=<handle> with
//     [{"a":"f","c":1,"ca":1,"r":1}] returns every descendant node; each node's
//     key (attribute "k") is AES-ECB encrypted with the share key. For files the
//     decrypted 32-byte key yields AES key = c[0:16]^c[16:32] and nonce =
//     c[16:24]; for folders the decrypted 16 bytes are the folder key. Names are
//     AES-CBC (zero IV) attributes prefixed with "MEGA{".
//   - file link (https://mega.nz/file/<handle>#<key>): <key> decodes to 32
//     bytes and is used directly (key = c[0:16]^c[16:32], nonce = c[16:24]).
//
// Streaming uses {"a":"g","g":1,...}: inside a folder the call carries the share
// handle in the query (?n=<handle>) and the file handle in the body ("n"), for a
// single file link it passes "p". The returned CDN URL serves AES-CTR encrypted
// bytes (counter = offset/16, IV = nonce || 0).

import (
	"bytes"
	"context"
	"crypto/aes"
	"crypto/cipher"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultPublicAPIBase is the MEGA API base URL used by the public-link client.
// It is a variable so tests can point it at an httptest server.
var DefaultPublicAPIBase = "https://g.api.mega.co.nz"

// publicRootID is the synthetic folder id used as the storage root for a
// single-file public link.
const publicRootID = "public-root"

// publicTreeTTL bounds how long the decrypted public folder tree is cached.
const publicTreeTTL = 5 * time.Minute

// publicDownloadTTL bounds how long a resolved CDN URL is reused by the native
// range reader before asking the API again.
const publicDownloadTTL = 15 * time.Minute

// publicChunkSize is the ciphertext chunk pulled per upstream request by the
// native range reader. It is a variable so tests can lower it.
var publicChunkSize int64 = 16 << 20

var (
	publicLinkFileRe   = regexp.MustCompile(`(?i)mega(?:\.co)?\.nz/file/([A-Za-z0-9_-]+)#([A-Za-z0-9_-]+)`)
	publicLinkFolderRe = regexp.MustCompile(`(?i)mega(?:\.co)?\.nz/folder/([A-Za-z0-9_-]+)#([A-Za-z0-9_-]+)(?:/file/([A-Za-z0-9_-]+))?`)
	publicLinkLegacyF  = regexp.MustCompile(`(?i)mega(?:\.co)?\.nz/#F!([A-Za-z0-9_-]+)!([A-Za-z0-9_-]+)(?:!([A-Za-z0-9_-]+))?`)
	publicLinkLegacy   = regexp.MustCompile(`(?i)mega(?:\.co)?\.nz/#!([A-Za-z0-9_-]+)!([A-Za-z0-9_-]+)`)
)

// publicLink is a parsed MEGA public share link.
type publicLink struct {
	IsFolder bool
	Handle   string // folder handle (folder link) or file handle (file link)
	KeyB64   string // base64url key from the link
	File     string // optional inner file handle (…/file/<handle>)
}

// parseMegaPublicLink parses the supported MEGA public link formats.
func parseMegaPublicLink(raw string) (publicLink, error) {
	link := strings.TrimSpace(raw)
	if link == "" {
		return publicLink{}, fmt.Errorf("public_url kosong")
	}
	if m := publicLinkFolderRe.FindStringSubmatch(link); m != nil {
		return publicLink{IsFolder: true, Handle: m[1], KeyB64: m[2], File: m[3]}, nil
	}
	if m := publicLinkFileRe.FindStringSubmatch(link); m != nil {
		return publicLink{IsFolder: false, Handle: m[1], KeyB64: m[2]}, nil
	}
	if m := publicLinkLegacyF.FindStringSubmatch(link); m != nil {
		return publicLink{IsFolder: true, Handle: m[1], KeyB64: m[2], File: m[3]}, nil
	}
	if m := publicLinkLegacy.FindStringSubmatch(link); m != nil {
		return publicLink{IsFolder: false, Handle: m[1], KeyB64: m[2]}, nil
	}
	return publicLink{}, fmt.Errorf("public_url bukan link MEGA publik yang dikenali: %q", raw)
}

// megaDecodeBase64 decodes a MEGA base64url value (padding optional).
func megaDecodeBase64(value string) ([]byte, error) {
	s := strings.TrimSpace(value)
	s = strings.TrimRight(s, "=")
	s = strings.ReplaceAll(s, "-", "+")
	s = strings.ReplaceAll(s, "_", "/")
	return base64.RawStdEncoding.DecodeString(s)
}

// megaAESECBDecrypt decrypts data with AES-128-ECB (no padding).
func megaAESECBDecrypt(key, data []byte) ([]byte, error) {
	if len(key) != 16 {
		return nil, fmt.Errorf("kunci AES harus 16 byte, dapat %d", len(key))
	}
	if len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("panjang ciphertext ECB tidak valid: %d", len(data))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(data))
	for i := 0; i < len(data); i += aes.BlockSize {
		block.Decrypt(out[i:i+aes.BlockSize], data[i:i+aes.BlockSize])
	}
	return out, nil
}

// megaAESCBCDecryptNoPad decrypts data with AES-128-CBC and zero IV without
// removing padding (MEGA attributes are NUL padded).
func megaAESCBCDecryptNoPad(key, data []byte) ([]byte, error) {
	if len(key) != 16 {
		return nil, fmt.Errorf("kunci AES harus 16 byte, dapat %d", len(key))
	}
	if len(data) == 0 || len(data)%aes.BlockSize != 0 {
		return nil, fmt.Errorf("panjang ciphertext CBC tidak valid: %d", len(data))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	iv := make([]byte, aes.BlockSize)
	out := make([]byte, len(data))
	cipher.NewCBCDecrypter(block, iv).CryptBlocks(out, data)
	return out, nil
}

// megaDecryptAttrName extracts the file/folder name from a MEGA attribute blob.
// A wrong key is reported as an error so callers can try other key candidates.
func megaDecryptAttrName(key []byte, attrB64 string) (string, error) {
	if strings.TrimSpace(attrB64) == "" {
		return "", fmt.Errorf("atribut MEGA kosong")
	}
	raw, err := megaDecodeBase64(attrB64)
	if err != nil {
		return "", fmt.Errorf("atribut MEGA bukan base64 valid: %w", err)
	}
	plain, err := megaAESCBCDecryptNoPad(key, raw)
	if err != nil {
		return "", err
	}
	if i := bytes.IndexByte(plain, 0); i >= 0 {
		plain = plain[:i]
	}
	if !bytes.HasPrefix(plain, []byte("MEGA{")) {
		return "", fmt.Errorf("atribut MEGA tidak dikenali")
	}
	var attr struct {
		Name string `json:"n"`
	}
	if err := json.Unmarshal(plain[4:], &attr); err != nil {
		return "", fmt.Errorf("atribut MEGA bukan JSON valid: %w", err)
	}
	return attr.Name, nil
}

// megaFileKeyIV derives the AES key and 8-byte nonce of a file from its 32-byte
// MEGA key material (key = c[0:16]^c[16:32], nonce = c[16:24]).
func megaFileKeyIV(material []byte) (key, iv []byte, err error) {
	if len(material) < 32 {
		return nil, nil, fmt.Errorf("kunci file MEGA terlalu pendek: %d byte", len(material))
	}
	key = make([]byte, 16)
	for i := 0; i < 16; i++ {
		key[i] = material[i] ^ material[16+i]
	}
	iv = append([]byte(nil), material[16:24]...)
	return key, iv, nil
}

// megaCTRStream membuat cipher.Stream AES-CTR MEGA yang diposisikan pada offset
// byte tertentu (counter = offset/16, IV 16 byte = nonce 8 byte || counter).
func megaCTRStream(key, iv []byte, offset int64) (cipher.Stream, error) {
	if len(key) != 16 {
		return nil, fmt.Errorf("kunci AES harus 16 byte, dapat %d", len(key))
	}
	if len(iv) < 8 {
		return nil, fmt.Errorf("nonce MEGA harus 8 byte, dapat %d", len(iv))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, err
	}
	counter := make([]byte, aes.BlockSize)
	copy(counter, iv[:8])
	binary.BigEndian.PutUint64(counter[8:], uint64(offset/aes.BlockSize))
	stream := cipher.NewCTR(block, counter)
	if skip := int(offset % aes.BlockSize); skip > 0 {
		scratch := make([]byte, skip)
		stream.XORKeyStream(scratch, scratch)
	}
	return stream, nil
}

// megaDecryptCTR decrypts ciphertext that starts at byte offset of the file.
func megaDecryptCTR(key, iv []byte, offset int64, ciphertext []byte) ([]byte, error) {
	stream, err := megaCTRStream(key, iv, offset)
	if err != nil {
		return nil, err
	}
	out := make([]byte, len(ciphertext))
	stream.XORKeyStream(out, ciphertext)
	return out, nil
}

// megaHex encodes bytes as lowercase hex (empty slice stays empty).
func megaHex(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	return hex.EncodeToString(b)
}

// mustHex decodes a hex string, returning nil on error.
func mustHex(s string) []byte {
	b, err := hex.DecodeString(strings.TrimSpace(s))
	if err != nil {
		return nil
	}
	return b
}

// publicNode is one decrypted node of a public MEGA tree.
type publicNode struct {
	hash     string
	parentID string
	isDir    bool
	name     string
	size     int64
	ts       int64
	key      []byte // file: 16-byte AES key; folder: 16-byte folder key
	iv       []byte // file only: 8-byte nonce
	children []*publicNode
}

// megaRawNode is the subset of a MEGA API "f" list entry used here.
type megaRawNode struct {
	Hash   string `json:"h"`
	Parent string `json:"p"`
	Type   int    `json:"t"`
	Size   int64  `json:"s"`
	Time   int64  `json:"ts"`
	Key    string `json:"k"`
	Attr   string `json:"a"`
}

// publicClient owns the anonymous MEGA API access and the cached tree of a
// public_url storage.
type publicClient struct {
	link    publicLink
	keyMat  []byte // folder: 16-byte share key; file: 32-byte key material
	apiBase string
	http    *http.Client

	mu     sync.Mutex
	nodes  map[string]*publicNode
	root   *publicNode
	single *publicNode // set for file links (and folder/...#key/file/<handle>)
	treeAt time.Time

	cdnMu  sync.Mutex
	cdnURL map[string]publicCDNEntry
}

// publicCDNEntry caches a resolved MEGA CDN URL.
type publicCDNEntry struct {
	url       string
	expiresAt time.Time
}

// megaDecodeResponse unwraps a MEGA API response: it accepts `[{...}]` and
// reports numeric error codes (top-level or element-level) as errors.
func megaDecodeResponse(raw []byte) (json.RawMessage, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 {
		return nil, fmt.Errorf("mega: respons API kosong")
	}
	if trimmed[0] != '[' {
		var code int64
		if err := json.Unmarshal(trimmed, &code); err == nil {
			return nil, megaCodeError(code)
		}
		return nil, fmt.Errorf("mega: respons API tidak dikenali")
	}
	var items []json.RawMessage
	if err := json.Unmarshal(trimmed, &items); err != nil {
		return nil, fmt.Errorf("mega: respons API bukan array valid: %w", err)
	}
	if len(items) == 0 {
		return nil, fmt.Errorf("mega: respons API kosong")
	}
	first := bytes.TrimSpace(items[0])
	if len(first) > 0 && first[0] != '{' {
		var code int64
		if err := json.Unmarshal(first, &code); err == nil {
			return nil, megaCodeError(code)
		}
	}
	return first, nil
}

// megaCodeError memberi pesan untuk kode error MEGA yang umum.
func megaCodeError(code int64) error {
	switch code {
	case -9:
		return fmt.Errorf("mega API: konten tidak ditemukan (kode -9)")
	case -11:
		return fmt.Errorf("mega API: akses ditolak (kode -11)")
	case -16:
		return fmt.Errorf("mega API: permintaan diblokir sementara (kode -16)")
	case -18:
		return fmt.Errorf("mega API: tidak tersedia sementara (kode -18)")
	default:
		return fmt.Errorf("mega API error %d", code)
	}
}

// post mengirim satu command ke MEGA /cs secara anonim.
func (c *publicClient) post(ctx context.Context, query url.Values, commands any) (json.RawMessage, error) {
	body, err := json.Marshal(commands)
	if err != nil {
		return nil, fmt.Errorf("mega: encode request: %w", err)
	}
	base := strings.TrimRight(c.apiBase, "/")
	if base == "" {
		base = DefaultPublicAPIBase
	}
	if query == nil {
		query = url.Values{}
	}
	if query.Get("id") == "" {
		query.Set("id", strconv.FormatInt(1000000000+time.Now().UnixNano()%2000000000, 10))
	}
	endpoint := base + "/cs?" + query.Encode()

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return nil, fmt.Errorf("mega: buat request: %w", err)
	}
	req.Header.Set("Content-Type", "application/json")
	client := c.http
	if client == nil {
		client = http.DefaultClient
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("mega: API tidak dapat dihubungi: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, fmt.Errorf("mega: gagal membaca respons API: %w", err)
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("mega: API HTTP %d", resp.StatusCode)
	}
	return megaDecodeResponse(raw)
}

// newPublicClient memvalidasi link + key material dan menyiapkan klien anonim.
func newPublicClient(link publicLink, apiBase string) (*publicClient, error) {
	keyMat, err := megaDecodeBase64(link.KeyB64)
	if err != nil {
		return nil, fmt.Errorf("public_url: key bukan base64url valid: %w", err)
	}
	if link.IsFolder {
		if len(keyMat) != 16 {
			return nil, fmt.Errorf("public_url: kunci folder MEGA harus 16 byte, dapat %d", len(keyMat))
		}
	} else if len(keyMat) != 32 {
		return nil, fmt.Errorf("public_url: kunci file MEGA harus 32 byte, dapat %d", len(keyMat))
	}
	return &publicClient{
		link:    link,
		keyMat:  keyMat,
		apiBase: apiBase,
		http:    &http.Client{Timeout: 60 * time.Second},
		cdnURL:  make(map[string]publicCDNEntry),
	}, nil
}

// decryptNode mendekripsi satu node mentah memakai share key folder. Mengembalikan
// (node, selfRoot, ok): selfRoot true bila handle node sama dengan pemilik di "k"
// (penanda root folder publik).
func (c *publicClient) decryptNode(raw megaRawNode, shareKey []byte) (*publicNode, bool, bool) {
	if raw.Hash == "" || (raw.Type != 0 && raw.Type != 1) {
		return nil, false, false
	}
	for _, alt := range strings.Split(raw.Key, "/") {
		parts := strings.Split(alt, ":")
		if len(parts) < 2 {
			continue
		}
		enc, err := megaDecodeBase64(parts[len(parts)-1])
		if err != nil || len(enc) == 0 || len(enc)%16 != 0 {
			continue
		}
		comp, err := megaAESECBDecrypt(shareKey, enc)
		if err != nil {
			continue
		}
		var key, iv []byte
		if raw.Type == 0 {
			key, iv, err = megaFileKeyIV(comp)
			if err != nil {
				continue
			}
		} else {
			if len(comp) < 16 {
				continue
			}
			key = append([]byte(nil), comp[:16]...)
		}
		name, err := megaDecryptAttrName(key, raw.Attr)
		if err != nil {
			continue // kandidat key salah; coba alternatif berikutnya
		}
		node := &publicNode{
			hash:     raw.Hash,
			parentID: raw.Parent,
			isDir:    raw.Type == 1,
			name:     name,
			size:     raw.Size,
			ts:       raw.Time,
			key:      key,
			iv:       iv,
		}
		return node, strings.TrimSpace(parts[0]) == raw.Hash, true
	}
	return nil, false, false
}

// fetchTree mengambil dan mendekripsi seluruh pohon folder publik.
func (c *publicClient) fetchTree(ctx context.Context, folderHandle string) (map[string]*publicNode, *publicNode, error) {
	q := url.Values{}
	q.Set("n", folderHandle)
	first, err := c.post(ctx, q, []map[string]any{{"a": "f", "c": 1, "ca": 1, "r": 1}})
	if err != nil {
		return nil, nil, err
	}
	var body struct {
		F []megaRawNode `json:"f"`
	}
	if err := json.Unmarshal(first, &body); err != nil {
		return nil, nil, fmt.Errorf("mega: respons daftar folder publik tidak valid: %w", err)
	}

	nodes := make(map[string]*publicNode, len(body.F))
	ordered := make([]*publicNode, 0, len(body.F))
	var selfRoot *publicNode
	for _, raw := range body.F {
		node, self, ok := c.decryptNode(raw, c.keyMat)
		if !ok {
			continue
		}
		nodes[node.hash] = node
		ordered = append(ordered, node)
		if self {
			selfRoot = node
		}
	}
	if len(nodes) == 0 {
		return nil, nil, fmt.Errorf("mega: folder publik kosong atau tidak dapat didekripsi")
	}
	for _, node := range ordered {
		if parent, ok := nodes[node.parentID]; ok && parent != node {
			parent.children = append(parent.children, node)
		}
	}
	root := selfRoot
	if root == nil {
		root = nodes[folderHandle]
	}
	if root == nil {
		for _, node := range ordered {
			if _, hasParent := nodes[node.parentID]; !hasParent && node.isDir {
				root = node
				break
			}
		}
	}
	if root == nil {
		return nil, nil, fmt.Errorf("mega: root folder publik tidak ditemukan")
	}
	return nodes, root, nil
}

// tree mengembalikan pohon folder publik yang di-cache (TTL publicTreeTTL).
func (c *publicClient) tree(ctx context.Context) (map[string]*publicNode, *publicNode, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.nodes != nil && c.root != nil && time.Since(c.treeAt) < publicTreeTTL {
		return c.nodes, c.root, nil
	}
	nodes, root, err := c.fetchTree(ctx, c.link.Handle)
	if err != nil {
		return nil, nil, err
	}
	c.nodes, c.root, c.treeAt = nodes, root, time.Now()
	return nodes, root, nil
}

// downloadURL mengembalikan URL CDN (cache TTL publicDownloadTTL).
func (c *publicClient) downloadURL(ctx context.Context, fileHandle string) (string, error) {
	c.cdnMu.Lock()
	if entry, ok := c.cdnURL[fileHandle]; ok && entry.expiresAt.After(time.Now()) {
		c.cdnMu.Unlock()
		return entry.url, nil
	}
	c.cdnMu.Unlock()

	linkURL, err := c.fetchDownloadURL(ctx, fileHandle)
	if err != nil {
		return "", err
	}
	c.cdnMu.Lock()
	c.cdnURL[fileHandle] = publicCDNEntry{url: linkURL, expiresAt: time.Now().Add(publicDownloadTTL)}
	c.cdnMu.Unlock()
	return linkURL, nil
}

// evictDownloadURL membuang URL CDN yang sudah ditolak CDN.
func (c *publicClient) evictDownloadURL(fileHandle string) {
	c.cdnMu.Lock()
	delete(c.cdnURL, fileHandle)
	c.cdnMu.Unlock()
}

// fetchDownloadURL meminta URL CDN lewat command "g". Untuk file di dalam folder
// publik, share handle dikirim di query (?n=) dan handle file di body ("n");
// untuk file link tunggal dipakai "p".
func (c *publicClient) fetchDownloadURL(ctx context.Context, fileHandle string) (string, error) {
	cmd := map[string]any{"a": "g", "g": 1}
	var q url.Values
	if c.link.IsFolder && c.link.Handle != fileHandle {
		q = url.Values{}
		q.Set("n", c.link.Handle)
		cmd["n"] = fileHandle
	} else {
		cmd["p"] = fileHandle
	}
	first, err := c.post(ctx, q, []map[string]any{cmd})
	if err != nil {
		return "", err
	}
	var body struct {
		G string `json:"g"`
	}
	if err := json.Unmarshal(first, &body); err != nil || strings.TrimSpace(body.G) == "" {
		return "", fmt.Errorf("mega: API tidak mengembalikan URL download untuk %s", fileHandle)
	}
	return strings.TrimSpace(body.G), nil
}

// fetchSingleFile mengambil metadata file untuk file link tunggal (size + nama).
func (c *publicClient) fetchSingleFile(ctx context.Context) (*publicNode, error) {
	key, iv, err := megaFileKeyIV(c.keyMat)
	if err != nil {
		return nil, err
	}
	first, err := c.post(ctx, nil, []map[string]any{{"a": "g", "g": 1, "p": c.link.Handle}})
	if err != nil {
		return nil, err
	}
	var body struct {
		URL  string `json:"g"`
		Size int64  `json:"s"`
		Attr string `json:"at"`
	}
	if err := json.Unmarshal(first, &body); err != nil {
		return nil, fmt.Errorf("mega: respons file link publik tidak valid: %w", err)
	}
	name := ""
	if body.Attr != "" {
		if parsed, aerr := megaDecryptAttrName(key, body.Attr); aerr == nil {
			name = parsed
		}
	}
	if name == "" {
		name = c.link.Handle
	}
	if body.URL != "" {
		c.cdnMu.Lock()
		c.cdnURL[c.link.Handle] = publicCDNEntry{url: body.URL, expiresAt: time.Now().Add(publicDownloadTTL)}
		c.cdnMu.Unlock()
	}
	return &publicNode{hash: c.link.Handle, name: name, size: body.Size, key: key, iv: iv}, nil
}
