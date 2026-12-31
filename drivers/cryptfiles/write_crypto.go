package cryptfiles

import (
	"crypto/rand"
	"fmt"
)

// This file holds the client-side crypto used when writing to cryptfiles.cloud:
// sealing folder names, and sealing/opening the per-file key fragment with the
// user master key (UMK). The formats are fixed by the service (see the public
// API documentation):
//
//   - Folder.name      = base64(nonce(24) || crypto_secretbox_easy(name, UMK))
//     i.e. the nonce is PACKED into the same base64 blob.
//   - FileKey fields   = encrypted_fragment (crypto_secretbox_easy(JSON, nonce, UMK))
//     and fragment_nonce (the 24-byte nonce) as SEPARATE base64 values.

// randomBytes returns n cryptographically random bytes.
func randomBytes(n int) ([]byte, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return nil, fmt.Errorf("cryptfiles: random source: %w", err)
	}
	return b, nil
}

// sealFolderName encodes a folder name the way cryptfiles.cloud stores it:
// base64(nonce(24) || crypto_secretbox_easy(name, UMK)).
func sealFolderName(name string, umk []byte) (string, error) {
	nonce, err := randomBytes(nonceSize)
	if err != nil {
		return "", err
	}
	ct, err := secretboxSeal([]byte(name), nonce, umk)
	if err != nil {
		return "", err
	}
	return encodeB64(append(nonce, ct...)), nil
}

// openFolderName decodes the value of Folder.name. It returns an error when the
// value is not a well-formed sealed name, so callers can fall back to the raw
// value for compatibility.
func openFolderName(encoded string, umk []byte) (string, error) {
	raw, err := decodeB64(encoded)
	if err != nil {
		return "", err
	}
	if len(raw) < nonceSize+secretboxOverhead {
		return "", fmt.Errorf("cryptfiles: sealed folder name is too short")
	}
	plain, err := secretboxOpen(raw[nonceSize:], raw[:nonceSize], umk)
	if err != nil {
		return "", err
	}
	return string(plain), nil
}

// sealKeyFragment wraps a key-fragment JSON payload with the UMK. The nonce is
// returned separately because cryptfiles stores it in FileKey.fragment_nonce.
func sealKeyFragment(plain []byte, umk []byte) (encrypted, nonce []byte, err error) {
	nonce, err = randomBytes(nonceSize)
	if err != nil {
		return nil, nil, err
	}
	encrypted, err = secretboxSeal(plain, nonce, umk)
	if err != nil {
		return nil, nil, err
	}
	return encrypted, nonce, nil
}

// openKeyFragment reverses sealKeyFragment.
func openKeyFragment(encrypted, nonce, umk []byte) ([]byte, error) {
	return secretboxOpen(encrypted, nonce, umk)
}
