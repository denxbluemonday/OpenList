package cryptfiles

import (
	"encoding/binary"
	"math/bits"
)

// This file implements BLAKE2b (RFC 7693) with support for a key, salt and
// personalization.
//
// cryptfiles.cloud encrypts with libsodium, and its per-chunk key derivation
// (crypto_kdf_derive_from_key) is a *keyed* BLAKE2b that also sets the salt and
// personalization fields of the BLAKE2b parameter block. The standard library
// (golang.org/x/crypto/blake2b) does not expose those fields, so a small
// standalone implementation is required. It is verified byte-for-byte against
// libsodium in the unit tests.

var blake2bIV = [8]uint64{
	0x6a09e667f3bcc908, 0xbb67ae8584caa73b,
	0x3c6ef372fe94f82b, 0xa54ff53a5f1d36f1,
	0x510e527fade682d1, 0x9b05688c2b3e6c1f,
	0x1f83d9abfb41bd6b, 0x5be0cd19137e2179,
}

var blake2bSigma = [12][16]byte{
	{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
	{14, 10, 4, 8, 9, 15, 13, 6, 1, 12, 0, 2, 11, 7, 5, 3},
	{11, 8, 12, 0, 5, 2, 15, 13, 10, 14, 3, 6, 7, 1, 9, 4},
	{7, 9, 3, 1, 13, 12, 11, 14, 2, 6, 5, 10, 4, 0, 15, 8},
	{9, 0, 5, 7, 2, 4, 10, 15, 14, 1, 11, 12, 6, 8, 3, 13},
	{2, 12, 6, 10, 0, 11, 8, 3, 4, 13, 7, 5, 15, 14, 1, 9},
	{12, 5, 1, 15, 14, 13, 4, 10, 0, 7, 6, 3, 9, 2, 8, 11},
	{13, 11, 7, 14, 12, 1, 3, 9, 5, 0, 15, 4, 8, 6, 2, 10},
	{6, 15, 14, 9, 11, 3, 0, 8, 12, 2, 13, 7, 1, 4, 10, 5},
	{10, 2, 8, 4, 7, 6, 1, 5, 15, 11, 9, 14, 3, 12, 13, 0},
	{0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15},
	{14, 10, 4, 8, 9, 15, 13, 6, 1, 12, 0, 2, 11, 7, 5, 3},
}

type blake2b struct {
	h      [8]uint64
	t      [2]uint64
	buf    [128]byte
	bufLen int
	size   int
}

// newBlake2b creates a BLAKE2b state. size is the digest length in bytes; key,
// salt and personal are optional and must be at most 64, 16 and 16 bytes.
func newBlake2b(size int, key, salt, personal []byte) *blake2b {
	b := &blake2b{size: size}
	b.h = blake2bIV

	// BLAKE2b parameter block (little-endian), XORed into the state.
	var param [64]byte
	param[0] = byte(size)
	param[1] = byte(len(key))
	param[2] = 1 // fanout
	param[3] = 1 // depth
	// leaf_length (4:8), node_offset (8:16), node_depth (16), inner_length (17) stay 0.
	copy(param[32:48], salt)
	copy(param[48:64], personal)
	for i := 0; i < 8; i++ {
		b.h[i] ^= binary.LittleEndian.Uint64(param[i*8:])
	}

	if len(key) > 0 {
		var keyBlock [128]byte
		copy(keyBlock[:], key)
		b.write(keyBlock[:])
	}
	return b
}

func (b *blake2b) write(p []byte) {
	for len(p) > 0 {
		if b.bufLen == len(b.buf) {
			b.compress(false)
			b.bufLen = 0
		}
		n := copy(b.buf[b.bufLen:], p)
		b.bufLen += n
		p = p[n:]
	}
}

func (b *blake2b) sum() []byte {
	b.compress(true)
	var out [64]byte
	for i := 0; i < 8; i++ {
		binary.LittleEndian.PutUint64(out[i*8:], b.h[i])
	}
	return out[:b.size]
}

func (b *blake2b) compress(last bool) {
	var m [16]uint64
	for i := 0; i < 16; i++ {
		m[i] = binary.LittleEndian.Uint64(b.buf[i*8:])
	}

	n := uint64(b.bufLen)
	b.t[0] += n
	if b.t[0] < n {
		b.t[1]++
	}

	var v [16]uint64
	copy(v[:8], b.h[:])
	copy(v[8:], blake2bIV[:])
	v[12] ^= b.t[0]
	v[13] ^= b.t[1]
	if last {
		v[14] ^= 0xffffffffffffffff
	}

	for r := 0; r < 12; r++ {
		s := &blake2bSigma[r]
		blake2bG(&v, 0, 4, 8, 12, m[s[0]], m[s[1]])
		blake2bG(&v, 1, 5, 9, 13, m[s[2]], m[s[3]])
		blake2bG(&v, 2, 6, 10, 14, m[s[4]], m[s[5]])
		blake2bG(&v, 3, 7, 11, 15, m[s[6]], m[s[7]])
		blake2bG(&v, 0, 5, 10, 15, m[s[8]], m[s[9]])
		blake2bG(&v, 1, 6, 11, 12, m[s[10]], m[s[11]])
		blake2bG(&v, 2, 7, 8, 13, m[s[12]], m[s[13]])
		blake2bG(&v, 3, 4, 9, 14, m[s[14]], m[s[15]])
	}

	for i := 0; i < 8; i++ {
		b.h[i] ^= v[i] ^ v[i+8]
	}
}

func blake2bG(v *[16]uint64, a, b, c, d int, x, y uint64) {
	v[a] += v[b] + x
	v[d] = bits.RotateLeft64(v[d]^v[a], -32)
	v[c] += v[d]
	v[b] = bits.RotateLeft64(v[b]^v[c], -24)
	v[a] += v[b] + y
	v[d] = bits.RotateLeft64(v[d]^v[a], -16)
	v[c] += v[d]
	v[b] = bits.RotateLeft64(v[b]^v[c], -63)
}

func blake2bSum(data []byte, size int, key, salt, personal []byte) []byte {
	b := newBlake2b(size, key, salt, personal)
	b.write(data)
	return b.sum()
}

// kdfDeriveFromKey implements libsodium crypto_kdf_derive_from_key: a keyed
// BLAKE2b with salt = little-endian subkey_id (zero padded to 16 bytes) and
// personal = ctx (zero padded to 16 bytes), over an empty message.
func kdfDeriveFromKey(id uint64, ctx string, key []byte, size int) []byte {
	var salt, personal [16]byte
	binary.LittleEndian.PutUint64(salt[:8], id)
	copy(personal[:], ctx)
	return blake2bSum(nil, size, key, salt[:], personal[:])
}
