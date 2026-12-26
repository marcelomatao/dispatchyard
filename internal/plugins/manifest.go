// Package plugins starts and checks the broker's plugins: separate
// programs, each with a signed manifest of what it needs, which an admin
// approves. The host starts a plugin only when its signature checks and
// its needs are all approved, with an empty environment, and hands it
// only what was granted.
package plugins

import (
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"slices"
	"strings"
)

// Errors of the package.
var (
	// ErrUnsigned is a plugin whose signature does not check against a
	// trusted publisher's key, or that has none.
	ErrUnsigned = errors.New("plugins: the plugin is not signed by a trusted publisher")
	// ErrNotApproved is a plugin that needs more than an admin approved,
	// or that no admin approved.
	ErrNotApproved = errors.New("plugins: the plugin needs what was not approved")
	// ErrInvalid is a manifest or an approval that cannot be right.
	ErrInvalid = errors.New("plugins: invalid")
)

// The kinds of plugin.
var kinds = []string{"agent_protocol", "runner", "model_account", "notifier", "identity", "vault", "policy"}

// The kinds of need a manifest may name.
var needKinds = []string{"setting", "secret", "network"}

// Manifest is what a plugin says it is and needs. It is signed with the
// plugin's program, so neither changes without the other.
type Manifest struct {
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Version string `json:"version"`
	Needs   []Need `json:"needs"`
}

// Need is one thing a plugin needs an admin to grant: a setting, a secret,
// or a network address it reaches, host:port.
type Need struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	// Why says what for, to the admin who approves it.
	Why string `json:"why"`
	// Optional says the plugin starts without it, at a default Why names.
	Optional bool `json:"optional,omitempty"`
}

// ParseManifest reads a manifest and checks it.
func ParseManifest(b []byte) (Manifest, error) {
	var m Manifest
	if err := decodeStrict(b, &m); err != nil {
		return Manifest{}, fmt.Errorf("%w: the manifest: %w", ErrInvalid, err)
	}
	if !isName(m.Name) || !slices.Contains(kinds, m.Kind) || m.Version == "" {
		return Manifest{}, fmt.Errorf("%w: the manifest needs a name of lower-case letters, digits and dashes, "+
			"a kind of %v and a version", ErrInvalid, kinds)
	}
	seen := map[string]bool{}
	for _, n := range m.Needs {
		if !isName(n.Name) || !slices.Contains(needKinds, n.Kind) || seen[n.Name] {
			return Manifest{}, fmt.Errorf("%w: need %q: each need has its own name and a kind of %v",
				ErrInvalid, n.Name, needKinds)
		}
		seen[n.Name] = true
	}
	return m, nil
}

func isName(s string) bool {
	if s == "" || len(s) > 63 || strings.HasPrefix(s, "-") {
		return false
	}
	for _, c := range s {
		if (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '-' && c != '_' {
			return false
		}
	}
	return true
}

// signedMessage is what a publisher signs: the program's SHA-256 and the
// manifest, exactly.
func signedMessage(program, manifest []byte) []byte {
	sum := sha256.Sum256(program)
	return append([]byte("dispatchyard-plugin-v1\n"+hex.EncodeToString(sum[:])+"\n"), manifest...)
}

// Sign returns the signature, in base64, of program with manifest, by a
// publisher's key.
func Sign(key ed25519.PrivateKey, program, manifest []byte) string {
	return base64.StdEncoding.EncodeToString(ed25519.Sign(key, signedMessage(program, manifest)))
}

// Verify checks sig, in base64, of program with manifest, against the
// trusted publishers' keys, and returns the manifest.
func Verify(trusted []ed25519.PublicKey, program, manifest []byte, sig string) (Manifest, error) {
	raw, err := base64.StdEncoding.DecodeString(strings.TrimSpace(sig))
	if err != nil || len(raw) != ed25519.SignatureSize {
		return Manifest{}, ErrUnsigned
	}
	msg := signedMessage(program, manifest)
	if !slices.ContainsFunc(trusted, func(k ed25519.PublicKey) bool { return ed25519.Verify(k, msg, raw) }) {
		return Manifest{}, ErrUnsigned
	}
	return ParseManifest(manifest)
}
