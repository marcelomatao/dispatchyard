// Package oidc signs people in to a cluster-mode broker with OpenID Connect:
// the Authorization Code flow with PKCE, state and nonce, an ID token checked
// by go-oidc, and a session kept on the server behind a cookie that holds
// only a random id. It also gives later handlers the signed-in person and a
// way to demand a fresh sign-in.
package oidc

import (
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
)

// idBytes is the size of every random value the package makes: session ids,
// sign-in ids, state and nonce. 32 bytes is 256 bits.
const idBytes = 32

// newID returns idBytes from crypto/rand, base64url-encoded without padding.
// crypto/rand.Read never fails: the program stops if the system's random
// source does.
func newID() string {
	b := make([]byte, idBytes)
	_, _ = rand.Read(b)
	return base64.RawURLEncoding.EncodeToString(b)
}

// storeKey is the key a Store keeps an id under: its SHA-256, so the store
// never holds a value a cookie could carry.
func storeKey(id string) string {
	sum := sha256.Sum256([]byte(id))
	return hex.EncodeToString(sum[:])
}
