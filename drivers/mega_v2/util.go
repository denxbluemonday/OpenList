package mega_v2

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"reflect"
	"strings"
	"time"
	"unsafe"

	"github.com/t3rm1n4l/go-mega"
)

// getSessionID extracts the session ID from a mega.Mega client.
// Uses the public GetSessionID() method provided by the go-mega library.
// Returns an empty string if the client is nil or not logged in.
func getSessionID(m *mega.Mega) string {
	if m == nil {
		return ""
	}
	return m.GetSessionID()
}

// routerConfigured reports whether the Egress Node path is
// usable. Both the base URL and the HMAC secret are needed to build a signed
// stream URL; if either is empty the driver falls back to streaming the file
// through OpenList itself (native proxy).
func (d *MegaV2) routerConfigured() bool {
	return strings.TrimSpace(d.RouterURL) != "" && strings.TrimSpace(d.HMACSecret) != ""
}

// exportPublicHandle exports (or reuses) the public link of a node and returns
// its public handle (the "p" identifier). Requires an authenticated client
// (the export call uses the account session), but the resulting handle allows
// the Egress Node to fetch the download URL WITHOUT any MEGA session.
func exportPublicHandle(m *mega.Mega, node *mega.Node) (string, error) {
	if m == nil || node == nil {
		return "", fmt.Errorf("mega client atau node nil")
	}
	link, err := m.Link(node, false)
	if err != nil {
		return "", fmt.Errorf("ekspor public link MEGA gagal: %w", err)
	}
	handle := extractPublicHandle(link)
	if handle == "" {
		return "", fmt.Errorf("tidak dapat mem-parse public handle dari public link %q", link)
	}
	return handle, nil
}

// extractPublicHandle extracts the public handle from a MEGA public link.
// Supported formats produced by the library and MEGA website:
//
//	https://mega.nz/#!<handle>
//	https://mega.nz/#!<handle>!<key>
//	https://mega.nz/file/<handle>#<key>
//	https://mega.nz/folder/<handle>#<key>
//
// Returns an empty string when no handle can be found.
func extractPublicHandle(link string) string {
	s := strings.TrimSpace(link)
	if s == "" {
		return ""
	}
	// New "file/folder" style: .../(file|folder)/<handle>#<key>
	for _, marker := range []string{"/file/", "/folder/"} {
		if i := strings.Index(s, marker); i >= 0 {
			rest := s[i+len(marker):]
			if j := strings.IndexByte(rest, '#'); j >= 0 {
				rest = rest[:j]
			}
			rest = strings.Trim(rest, "/ ")
			if rest != "" {
				return rest
			}
		}
	}
	// Legacy hashbang style: .../#!<handle>[!<key>]
	if i := strings.Index(s, "#!"); i >= 0 {
		rest := s[i+2:]
		if j := strings.IndexByte(rest, '!'); j >= 0 {
			rest = rest[:j]
		}
		rest = strings.TrimSpace(rest)
		if rest != "" {
			return rest
		}
	}
	return ""
}

// extractNodeMeta extracts the unexported key and iv from mega.Node using reflection.
// Returns:
//   - nodeID: The node hash (publicly accessible via GetHash())
//   - keyHex: 32-character hex string (16-byte AES-128 key)
//   - ivHex: 16-character hex string (8-byte nonce)
//
// The key and iv fields in mega.Node are unexported, so we use unsafe pointer
// arithmetic to access them from the embedded NodeMeta struct.
func extractNodeMeta(node *mega.Node) (nodeID, keyHex, ivHex string, err error) {
	if node == nil {
		err = fmt.Errorf("node is nil")
		return
	}

	// Get node ID (public method)
	nodeID = node.GetHash()

	// Check file type - folders don't have the same encryption structure
	if node.GetType() != mega.FILE {
		// For folders, we only return nodeID
		return
	}

	// Use reflection to access the unexported 'meta' field
	nodeValue := reflect.ValueOf(node).Elem()
	metaField := nodeValue.FieldByName("meta")

	if !metaField.IsValid() {
		err = fmt.Errorf("meta field not found in Node struct")
		return
	}

	// meta is a NodeMeta struct with unexported fields
	// NodeMeta struct layout:
	//   key     []byte  (offset 0)
	//   compkey []byte  (offset 24)
	//   iv      []byte  (offset 48)
	//   mac     []byte  (offset 72)

	metaPtr := unsafe.Pointer(metaField.UnsafeAddr())
	metaStruct := (*NodeMetaAccessor)(metaPtr)

	if len(metaStruct.Key) < 16 {
		err = fmt.Errorf("key too short or empty (len=%d)", len(metaStruct.Key))
		return
	}

	if len(metaStruct.Iv) < 8 {
		err = fmt.Errorf("iv too short or empty (len=%d)", len(metaStruct.Iv))
		return
	}

	// Extract 16-byte AES key
	keyHex = hex.EncodeToString(metaStruct.Key[:16])

	// Extract 8-byte nonce (will be expanded by Egress Node to 16-byte CTR IV)
	ivHex = hex.EncodeToString(metaStruct.Iv[:8])

	return
}

// NodeMetaAccessor mirrors the mega.NodeMeta struct layout
// to allow unsafe access to unexported fields.
// Based on github.com/t3rm1n4l/go-mega/mega.go:
//
//	type NodeMeta struct {
//		key     []byte
//		compkey []byte
//		iv      []byte
//		mac     []byte
//	}
type NodeMetaAccessor struct {
	Key     []byte
	Compkey []byte
	Iv      []byte
	Mac     []byte
}

// buildSignedURL constructs a signed redirect URL for the Egress Node.
//
// URL Format:
//
//	{routerURL}/stream?provider={providerTag}&nid={nodeID}&sid={sessionID}&key={keyHex}&iv={ivHex}&size={size}&name={encodedName}&exp={exp}&sig={sig}
//
// Canonical Payload Format for HMAC-SHA256 (used for signature):
//
//	{providerTag}:{nodeID}:{sessionID}:{keyHex}:{ivHex}:{size}:{exp}
//
// The session ID (sid) is required for MEGA API calls to fetch download URLs
// for private files. Without a valid sid, the API returns error -9 (Object not found)
// for non-public files.
//
// This canonical format must be synchronized with:
//   - Egress Node (asr) signature verification
//   - Egress Node (alist-proxy-node) signature verification
//
// The Egress Node will:
//  1. Verify HMAC-SHA256 signature
//  2. Check expiration timestamp
//  3. Call MEGA API (POST https://g.api.mega.co.nz/cs?sid=<sid>) to get CDN download URL ({"a":"g"})
//  4. Stream encrypted content and decrypt with AES-128-CTR using key + iv
func buildSignedURL(routerURL, providerTag, nodeID, sid, keyHex, ivHex string, size int64, fileName string, exp int64, hmacSecret string) string {
	// Clean trailing slash from router URL
	routerURL = strings.TrimRight(routerURL, "/")

	// Build canonical payload for HMAC signature
	// Format: {providerTag}:{nodeID}:{sid}:{keyHex}:{ivHex}:{size}:{exp}
	canonicalPayload := fmt.Sprintf("%s:%s:%s:%s:%s:%d:%d", providerTag, nodeID, sid, keyHex, ivHex, size, exp)

	// Generate HMAC-SHA256 signature (lowercase hex)
	mac := hmac.New(sha256.New, []byte(hmacSecret))
	mac.Write([]byte(canonicalPayload))
	sig := hex.EncodeToString(mac.Sum(nil))

	// URL-encode the file name
	encodedName := url.QueryEscape(fileName)

	// Build the final signed URL with sid parameter
	signedURL := fmt.Sprintf("%s/stream?provider=%s&nid=%s&sid=%s&key=%s&iv=%s&size=%d&name=%s&exp=%d&sig=%s",
		routerURL,
		url.QueryEscape(providerTag),
		url.QueryEscape(nodeID),
		url.QueryEscape(sid),
		url.QueryEscape(keyHex),
		url.QueryEscape(ivHex),
		size,
		encodedName,
		exp,
		sig,
	)

	return signedURL
}

// buildSignedURLPublicLink constructs a sessionless signed redirect URL using a
// MEGA public handle ("p") instead of a session id ("sid").
//
// URL Format:
//
//	{routerURL}/stream?provider={providerTag}&nid={nodeID}&p={publicHandle}&key={keyHex}&iv={ivHex}&size={size}&name={encodedName}&exp={exp}&sig={sig}
//
// Canonical Payload Format for HMAC-SHA256 (same 7 fields as the private mode,
// dengan identifier publik di slot ketiga):
//
//	{providerTag}:{nodeID}:{publicHandle}:{keyHex}:{ivHex}:{size}:{exp}
//
// This canonical format MUST stay in sync with the Egress Node and the Egress
// Node / edge worker signature verification.
func buildSignedURLPublicLink(routerURL, providerTag, nodeID, publicHandle, keyHex, ivHex string, size int64, fileName string, exp int64, hmacSecret string) string {
	routerURL = strings.TrimRight(routerURL, "/")

	canonicalPayload := fmt.Sprintf("%s:%s:%s:%s:%s:%d:%d", providerTag, nodeID, publicHandle, keyHex, ivHex, size, exp)

	mac := hmac.New(sha256.New, []byte(hmacSecret))
	mac.Write([]byte(canonicalPayload))
	sig := hex.EncodeToString(mac.Sum(nil))

	encodedName := url.QueryEscape(fileName)

	return fmt.Sprintf("%s/stream?provider=%s&nid=%s&p=%s&key=%s&iv=%s&size=%d&name=%s&exp=%d&sig=%s",
		routerURL,
		url.QueryEscape(providerTag),
		url.QueryEscape(nodeID),
		url.QueryEscape(publicHandle),
		url.QueryEscape(keyHex),
		url.QueryEscape(ivHex),
		size,
		encodedName,
		exp,
		sig,
	)
}

// calculateExpiration calculates the expiration timestamp from TTL.
func calculateExpiration(ttl int) int64 {
	return time.Now().Unix() + int64(ttl)
}

// DefaultTokenTTL is the fallback validity (seconds) of a signed stream URL
// when token_ttl is not configured on the storage.
const DefaultTokenTTL = 3600

// tokenTTL returns the configured signed URL TTL or the default when unset.
func (d *MegaV2) tokenTTL() int {
	if d.TokenTTL > 0 {
		return d.TokenTTL
	}
	return DefaultTokenTTL
}

// buildSignedURLPublicFolder constructs a sessionless signed URL for a file
// inside a public folder: parameter pf carries the folder share handle while
// nid carries the file handle. The canonical HMAC payload keeps the same
// 7-field format with the folder handle in the identifier slot:
//
//	{providerTag}:{nodeID}:{folderHandle}:{keyHex}:{ivHex}:{size}:{exp}
func buildSignedURLPublicFolder(routerURL, providerTag, nodeID, folderHandle, keyHex, ivHex string, size int64, fileName string, exp int64, hmacSecret string) string {
	routerURL = strings.TrimRight(routerURL, "/")

	canonicalPayload := fmt.Sprintf("%s:%s:%s:%s:%s:%d:%d",
		providerTag, nodeID, folderHandle, keyHex, ivHex, size, exp)

	mac := hmac.New(sha256.New, []byte(hmacSecret))
	mac.Write([]byte(canonicalPayload))
	sig := hex.EncodeToString(mac.Sum(nil))

	encodedName := url.QueryEscape(fileName)

	return fmt.Sprintf("%s/stream?provider=%s&nid=%s&pf=%s&key=%s&iv=%s&size=%d&name=%s&exp=%d&sig=%s",
		routerURL,
		url.QueryEscape(providerTag),
		url.QueryEscape(nodeID),
		url.QueryEscape(folderHandle),
		url.QueryEscape(keyHex),
		url.QueryEscape(ivHex),
		size,
		encodedName,
		exp,
		sig,
	)
}
