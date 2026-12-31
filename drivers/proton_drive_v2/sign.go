package proton_drive_v2

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/url"
	"strconv"
	"strings"
)

const defaultProviderTag = "proton"

// providerTag returns the normalized (lowercase) provider identifier.
func (d *ProtonDriveV2) providerTag() string {
	tag := strings.ToLower(strings.TrimSpace(d.ProviderTag))
	if tag == "" {
		return defaultProviderTag
	}
	return tag
}

func (d *ProtonDriveV2) routerConfigured() bool {
	return strings.TrimSpace(d.RouterURL) != "" && strings.TrimSpace(d.HMACSecret) != ""
}

// canonicalProtonPayload builds the exact string that is HMAC-signed:
//
//	{provider}:{sid}:{lid}:{rev}:{key}:{size}:{exp}
func canonicalProtonPayload(providerTag, shareID, linkID, revisionID, keyHex string, size, expire int64) string {
	return fmt.Sprintf("%s:%s:%s:%s:%s:%d:%d", providerTag, shareID, linkID, revisionID, keyHex, size, expire)
}

// signProton returns the lowercase-hex HMAC-SHA256 signature of the canonical
// payload.
func signProton(providerTag, shareID, linkID, revisionID, keyHex string, size, expire int64, secret string) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write([]byte(canonicalProtonPayload(providerTag, shareID, linkID, revisionID, keyHex, size, expire)))
	return hex.EncodeToString(mac.Sum(nil))
}

// signedStreamParams carries the inputs for buildSignedURL.
type signedStreamParams struct {
	RouterURL   string
	ProviderTag string
	ShareID     string
	LinkID      string
	RevisionID  string
	KeyHex      string
	Size        int64
	Name        string
	Expire      int64
	HMACSecret  string
}

// buildSignedURL constructs the signed stream URL.
//
// The signature covers provider/sid/lid/rev/key/size/exp (not name).
func buildSignedURL(p signedStreamParams) string {
	routerURL := strings.TrimRight(p.RouterURL, "/")
	provider := strings.ToLower(strings.TrimSpace(p.ProviderTag))
	sig := signProton(provider, p.ShareID, p.LinkID, p.RevisionID, p.KeyHex, p.Size, p.Expire, p.HMACSecret)

	query := url.Values{}
	query.Set("provider", provider)
	query.Set("sid", p.ShareID)
	query.Set("lid", p.LinkID)
	query.Set("rev", p.RevisionID)
	query.Set("key", p.KeyHex)
	query.Set("size", strconv.FormatInt(p.Size, 10))
	query.Set("name", p.Name)
	query.Set("exp", strconv.FormatInt(p.Expire, 10))
	query.Set("sig", sig)

	return routerURL + "/stream?" + query.Encode()
}
