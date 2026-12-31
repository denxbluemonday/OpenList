package cryptfiles

import (
	"encoding/base64"
	"errors"
	"fmt"
	"strings"

	"golang.org/x/crypto/chacha20poly1305"
	"golang.org/x/crypto/nacl/secretbox"
)

const (
	// kdfContext is the libsodium crypto_kdf context used by cryptfiles.cloud.
	kdfContext = "cryptfls"

	dekSize     = 32
	nonceSize   = 24
	chunkKeyLen = 32

	// secretboxOverhead is the crypto_secretbox_easy overhead (16-byte tag).
	secretboxOverhead = secretbox.Overhead
)

var (
	errDecrypt = errors.New("cryptfiles: authentication failed (wrong password/key or corrupted data)")
)

// generichash256 is libsodium crypto_generichash(32, data): an unkeyed
// BLAKE2b-256. It is used to derive the master-key wrap key from the account
// password and salt.
func generichash256(data []byte) []byte {
	return blake2bSum(data, 32, nil, nil, nil)
}

// chunkKey derives the per-chunk XChaCha20-Poly1305 key from the file DEK.
func chunkKey(dek []byte, index uint64) ([]byte, error) {
	if len(dek) != dekSize {
		return nil, fmt.Errorf("cryptfiles: invalid DEK length %d", len(dek))
	}
	return kdfDeriveFromKey(index, kdfContext, dek, chunkKeyLen), nil
}

// secretboxOpen is libsodium crypto_secretbox_open_easy (XSalsa20-Poly1305).
func secretboxOpen(ciphertext, nonce, key []byte) ([]byte, error) {
	if len(key) != dekSize {
		return nil, fmt.Errorf("cryptfiles: invalid key length %d", len(key))
	}
	if len(nonce) != nonceSize {
		return nil, fmt.Errorf("cryptfiles: invalid nonce length %d", len(nonce))
	}
	var n [nonceSize]byte
	copy(n[:], nonce)
	var k [dekSize]byte
	copy(k[:], key)
	out, ok := secretbox.Open(nil, ciphertext, &n, &k)
	if !ok {
		return nil, errDecrypt
	}
	return out, nil
}

// xchachaDecrypt is libsodium crypto_aead_xchacha20poly1305_ietf_decrypt.
func xchachaDecrypt(ciphertext, nonce, key, aad []byte) ([]byte, error) {
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, fmt.Errorf("cryptfiles: invalid chunk key: %w", err)
	}
	if len(nonce) != aead.NonceSize() {
		return nil, fmt.Errorf("cryptfiles: invalid chunk nonce length %d", len(nonce))
	}
	out, err := aead.Open(nil, nonce, ciphertext, aad)
	if err != nil {
		return nil, fmt.Errorf("cryptfiles: chunk decryption failed: %w", err)
	}
	return out, nil
}

// decodeB64 decodes the libsodium default base64 variant: URL-safe, no padding.
// Padding is tolerated in case a producer adds it.
func decodeB64(s string) ([]byte, error) {
	s = strings.TrimRight(strings.TrimSpace(s), "=")
	return base64.RawURLEncoding.DecodeString(s)
}

// encodeB64 is the inverse of decodeB64: libsodium default base64 (URL-safe,
// no padding).
func encodeB64(b []byte) string {
	return base64.RawURLEncoding.EncodeToString(b)
}

// xchachaSeal is libsodium crypto_aead_xchacha20poly1305_ietf_encrypt. The
// output is ciphertext followed by the 16-byte Poly1305 tag; the nonce is not
// included.
func xchachaSeal(plaintext, nonce, key, aad []byte) ([]byte, error) {
	aead, err := chacha20poly1305.NewX(key)
	if err != nil {
		return nil, fmt.Errorf("cryptfiles: invalid chunk key: %w", err)
	}
	if len(nonce) != aead.NonceSize() {
		return nil, fmt.Errorf("cryptfiles: invalid chunk nonce length %d", len(nonce))
	}
	return aead.Seal(nil, nonce, plaintext, aad), nil
}

// secretboxSeal is libsodium crypto_secretbox_easy (XSalsa20-Poly1305). The
// output is mac||ciphertext; the nonce is NOT prepended.
func secretboxSeal(plaintext, nonce, key []byte) ([]byte, error) {
	if len(key) != dekSize {
		return nil, fmt.Errorf("cryptfiles: invalid key length %d", len(key))
	}
	if len(nonce) != nonceSize {
		return nil, fmt.Errorf("cryptfiles: invalid nonce length %d", len(nonce))
	}
	var n [nonceSize]byte
	copy(n[:], nonce)
	var k [dekSize]byte
	copy(k[:], key)
	return secretbox.Seal(nil, plaintext, &n, &k), nil
}
