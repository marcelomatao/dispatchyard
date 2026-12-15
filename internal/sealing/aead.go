package sealing

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
)

// Both data keys (wrapped by the master key) and fields (sealed by a data key)
// use one layout: a version byte, a random 12-byte nonce, then the AES-256-GCM
// ciphertext with its 16-byte tag. The version byte and the additional data are
// authenticated, so changing any byte, or opening under other additional data,
// fails. Random nonces keep a key safe for about 2^32 seals, far more than one
// customer's fields will need.
const (
	nonceSize = 12
	tagSize   = 16
)

// errOpen is returned by open; callers wrap it in ErrDecrypt or ErrKeyUnwrap.
var errOpen = errors.New("authentication failed")

// seal encrypts plaintext under key with a fresh random nonce.
func seal(key []byte, version byte, plaintext, ad []byte) ([]byte, error) {
	aead, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	out := make([]byte, 1+nonceSize, 1+nonceSize+len(plaintext)+tagSize)
	out[0] = version
	if _, err := rand.Read(out[1:]); err != nil {
		return nil, fmt.Errorf("sealing: nonce: %w", err)
	}
	return aead.Seal(out, out[1:], plaintext, append([]byte{version}, ad...)), nil
}

// open decrypts what seal made with the same key, version and additional data.
func open(key []byte, version byte, sealed, ad []byte) ([]byte, error) {
	if len(sealed) < 1+nonceSize+tagSize {
		return nil, fmt.Errorf("%w: %d bytes is too short", errOpen, len(sealed))
	}
	if sealed[0] != version {
		return nil, fmt.Errorf("%w: unknown version %d", errOpen, sealed[0])
	}
	aead, err := newGCM(key)
	if err != nil {
		return nil, err
	}
	plaintext, err := aead.Open(nil, sealed[1:1+nonceSize], sealed[1+nonceSize:], append([]byte{version}, ad...))
	if err != nil {
		return nil, errOpen
	}
	return plaintext, nil
}

func newGCM(key []byte) (cipher.AEAD, error) {
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("sealing: cipher: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("sealing: gcm: %w", err)
	}
	return aead, nil
}

// additionalData joins its parts, each with a 4-byte length in front, so no
// two different lists of parts give the same bytes.
func additionalData(parts ...[]byte) []byte {
	n := 0
	for _, p := range parts {
		n += 4 + len(p)
	}
	b := make([]byte, 0, n)
	for _, p := range parts {
		b = binary.BigEndian.AppendUint32(b, uint32(len(p))) //nolint:gosec // customer ids and bindings are far below 4 GiB
		b = append(b, p...)
	}
	return b
}
