package oidc

import (
	"crypto/aes"
	"crypto/cipher"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// A sign-in under way travels in the login cookie, sealed, so starting one
// holds nothing on the server and no number of them can keep anyone out.
// The cookie is a version byte, a random 12-byte nonce and the AES-256-GCM
// ciphertext of the Login as JSON with its tag, base64url without padding.
// The version byte and loginAD are authenticated, so a changed byte, or a
// value sealed for another use, does not open.
const (
	loginVersion = 1
	loginAD      = "dispatchyard sign-in under way"
	// maxLoginCookie bounds the cookie's value, well inside the 4096 bytes
	// a browser keeps for one cookie.
	maxLoginCookie = 3800
)

// errLoginCookie is returned for a login cookie that does not open: changed,
// sealed under another key, too long or expired.
var errLoginCookie = errors.New("oidc: the login cookie is not valid")

// loginSealer seals and opens login cookies under one key.
type loginSealer struct{ aead cipher.AEAD }

// newLoginSealer returns a sealer for key, which must be 32 bytes.
func newLoginSealer(key []byte) (*loginSealer, error) {
	if len(key) != 32 {
		return nil, fmt.Errorf("oidc: the login key is %d bytes, want 32", len(key))
	}
	block, err := aes.NewCipher(key)
	if err != nil {
		return nil, fmt.Errorf("oidc: login key: %w", err)
	}
	aead, err := cipher.NewGCM(block)
	if err != nil {
		return nil, fmt.Errorf("oidc: login key: %w", err)
	}
	return &loginSealer{aead: aead}, nil
}

// seal returns the login cookie's value for l.
func (s *loginSealer) seal(l Login) (string, error) {
	plain, err := json.Marshal(l)
	if err != nil {
		return "", fmt.Errorf("oidc: seal the sign-in: %w", err)
	}
	nonce := make([]byte, s.aead.NonceSize())
	_, _ = rand.Read(nonce)
	out := make([]byte, 0, 1+len(nonce)+len(plain)+s.aead.Overhead())
	out = append(append(out, loginVersion), nonce...)
	out = s.aead.Seal(out, nonce, plain, s.ad(loginVersion))
	v := base64.RawURLEncoding.EncodeToString(out)
	if len(v) > maxLoginCookie {
		return "", errors.New("oidc: the sign-in is too large for its cookie")
	}
	return v, nil
}

// open returns the Login in the cookie value v, or errLoginCookie when v
// does not open or the sign-in expired by now.
func (s *loginSealer) open(v string, now time.Time) (Login, error) {
	if len(v) > maxLoginCookie {
		return Login{}, errLoginCookie
	}
	raw, err := base64.RawURLEncoding.DecodeString(v)
	ns := s.aead.NonceSize()
	if err != nil || len(raw) < 1+ns+s.aead.Overhead() || raw[0] != loginVersion {
		return Login{}, errLoginCookie
	}
	plain, err := s.aead.Open(nil, raw[1:1+ns], raw[1+ns:], s.ad(raw[0]))
	if err != nil {
		return Login{}, errLoginCookie
	}
	var l Login
	if err := json.Unmarshal(plain, &l); err != nil || !now.Before(l.ExpiresAt) {
		return Login{}, errLoginCookie
	}
	return l, nil
}

func (s *loginSealer) ad(version byte) []byte {
	return append([]byte{version}, loginAD...)
}
