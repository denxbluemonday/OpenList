package cryptfiles

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

// defaultProviderTag is the provider identifier understood by the Egress Node.
const defaultProviderTag = "cryptfiles"

// providerTag returns the normalized (lowercase) provider identifier.
func (d *CryptFiles) providerTag() string {
	tag := strings.ToLower(strings.TrimSpace(d.ProviderTag))
	if tag == "" {
		return defaultProviderTag
	}
	return tag
}

// routerConfigured reports whether the Egress Node path is usable. A signed
// stream URL needs both the router base URL and the HMAC secret; if either is
// missing the driver falls back to decrypting the chunks inside OpenList
// (native proxy).
func (d *CryptFiles) routerConfigured() bool {
	return strings.TrimSpace(d.RouterURL) != "" && strings.TrimSpace(d.HMACSecret) != ""
}

// canonicalCryptfilesPayload builds the exact string that is HMAC-signed.
//
// It MUST stay byte-for-byte identical to the Egress Node verifier and the
// proxy node verifier:
//
//	{provider}:{fid}:{keyHex}:{size}:{exp}
func canonicalCryptfilesPayload(providerTag, fileID, keyHex string, size, expire int64) string {
	return fmt.Sprintf("%s:%s:%s:%d:%d", providerTag, fileID, keyHex, size, expire)
}

// signCryptfiles returns the lowercase-hex HMAC-SHA256 signature of the
// canonical payload.
func signCryptfiles(providerTag, fileID, keyHex string, size, expire int64, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(canonicalCryptfilesPayload(providerTag, fileID, keyHex, size, expire)))
	return hex.EncodeToString(mac.Sum(nil))
}

// buildSignedURL constructs the signed Egress Node stream URL.
//
// URL format:
//
//	{RouterURL}/stream?provider={tag}&fid={fid}&key={key}&size={size}&name={name}&exp={exp}&sig={sig}
//
// The signature covers provider/fid/key/size/exp (not name); the Egress Node
// and proxy node reconstruct the same canonical payload.
func buildSignedURL(routerURL, providerTag, fileID, keyHex string, size int64, name string, expire int64, secret string) string {
	routerURL = strings.TrimRight(routerURL, "/")
	provider := strings.ToLower(strings.TrimSpace(providerTag))
	if provider == "" {
		provider = defaultProviderTag
	}
	sig := signCryptfiles(provider, fileID, keyHex, size, expire, secret)

	query := url.Values{}
	query.Set("provider", provider)
	query.Set("fid", fileID)
	query.Set("key", keyHex)
	query.Set("size", strconv.FormatInt(size, 10))
	query.Set("name", name)
	query.Set("exp", strconv.FormatInt(expire, 10))
	query.Set("sig", sig)

	return routerURL + "/stream?" + query.Encode()
}
