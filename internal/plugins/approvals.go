package plugins

import (
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
)

// maxApprovalsFile bounds the plugins file.
const maxApprovalsFile = 1 << 20

// Approvals is the plugins file: the publishers whose signatures the
// broker trusts, and the plugins an admin approved, with what each was
// granted. A plugin that is not in it does not start.
type Approvals struct {
	Publishers []Publisher `json:"publishers"`
	Plugins    []Approval  `json:"plugins"`
}

// Publisher is someone who signs plugins: a name and an Ed25519 public
// key, in base64.
type Publisher struct {
	Name string `json:"name"`
	Key  string `json:"key"`
}

// Approval is one approved plugin: its name, which publisher must have
// signed it, the absolute path of its program, and a value for each need
// granted. A secret's value is the path of a file that holds it, which
// only its owner may read. The manifest and the signature are beside the
// program, as Program+".manifest.json" and Program+".sig". Reads are
// files and directories, by absolute path, that a sandboxed plugin may
// read beyond its own: none unless the admin names them.
//
// Socket, in place of all but the name, is the absolute path of a unix
// socket where the plugin runs already, away from the broker, as Expose
// serves it: its signature and its grants were checked there.
type Approval struct {
	Name      string            `json:"name"`
	Publisher string            `json:"publisher"`
	Program   string            `json:"program"`
	Grants    map[string]string `json:"grants"`
	Reads     []string          `json:"reads,omitempty"`
	Socket    string            `json:"socket,omitempty"`
}

// maxSocketPath is the longest path a unix socket may have on every system.
const maxSocketPath = 103

// LoadApprovals reads and checks the plugins file at path.
func LoadApprovals(path string) (Approvals, error) {
	f, err := os.Open(path) //nolint:gosec // the admin names the file
	if err != nil {
		return Approvals{}, fmt.Errorf("plugins: the plugins file: %w", err)
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, maxApprovalsFile+1))
	if err != nil {
		return Approvals{}, fmt.Errorf("plugins: the plugins file: %w", err)
	}
	if len(b) > maxApprovalsFile {
		return Approvals{}, fmt.Errorf("%w: the plugins file is over 1 MiB", ErrInvalid)
	}
	var a Approvals
	if err := decodeStrict(b, &a); err != nil {
		return Approvals{}, fmt.Errorf("%w: the plugins file %s: %w", ErrInvalid, path, err)
	}
	if err := a.check(); err != nil {
		return Approvals{}, fmt.Errorf("the plugins file %s: %w", path, err)
	}
	return a, nil
}

// Local reports whether the broker starts any of the plugins itself.
func (a Approvals) Local() bool {
	return slices.ContainsFunc(a.Plugins, func(p Approval) bool { return p.Socket == "" })
}

func (a Approvals) check() error {
	var errs []error
	names := map[string]bool{}
	for _, p := range a.Publishers {
		if _, err := publicKey(p.Key); err != nil || !isName(p.Name) || names[p.Name] {
			errs = append(errs, fmt.Errorf("%w: publisher %q: each has its own name and an Ed25519 key in base64",
				ErrInvalid, p.Name))
		}
		names[p.Name] = true
	}
	plugins := map[string]bool{}
	for _, p := range a.Plugins {
		switch {
		case !isName(p.Name) || plugins[p.Name]:
			errs = append(errs, fmt.Errorf("%w: plugin %q: each has its own name", ErrInvalid, p.Name))
		case p.Socket != "":
			if p.Publisher != "" || p.Program != "" || len(p.Grants) > 0 || len(p.Reads) > 0 {
				errs = append(errs, fmt.Errorf("%w: plugin %q: a plugin with a socket runs elsewhere, "+
					"with its publisher, program, grants and reads there", ErrInvalid, p.Name))
			}
			if !filepath.IsAbs(p.Socket) || filepath.Clean(p.Socket) != p.Socket || len(p.Socket) > maxSocketPath {
				errs = append(errs, fmt.Errorf("%w: plugin %q: socket is not a clean absolute path of at most %d bytes",
					ErrInvalid, p.Name, maxSocketPath))
			}
		case !names[p.Publisher]:
			errs = append(errs, fmt.Errorf("%w: plugin %q: publisher %q is not in publishers", ErrInvalid, p.Name, p.Publisher))
		case !filepath.IsAbs(p.Program) || filepath.Clean(p.Program) != p.Program:
			errs = append(errs, fmt.Errorf("%w: plugin %q: program is not a clean absolute path", ErrInvalid, p.Name))
		case slices.ContainsFunc(p.Reads, func(r string) bool { return !filepath.IsAbs(r) || filepath.Clean(r) != r }):
			errs = append(errs, fmt.Errorf("%w: plugin %q: each of reads is a clean absolute path", ErrInvalid, p.Name))
		}
		plugins[p.Name] = true
	}
	return errors.Join(errs...)
}

// keysOf returns the key of the named publisher.
func (a Approvals) keysOf(publisher string) []ed25519.PublicKey {
	i := slices.IndexFunc(a.Publishers, func(p Publisher) bool { return p.Name == publisher })
	if i < 0 {
		return nil
	}
	k, err := publicKey(a.Publishers[i].Key)
	if err != nil {
		return nil
	}
	return []ed25519.PublicKey{k}
}

func publicKey(s string) (ed25519.PublicKey, error) {
	raw, err := base64.StdEncoding.DecodeString(s)
	if err != nil || len(raw) != ed25519.PublicKeySize {
		return nil, ErrInvalid
	}
	return ed25519.PublicKey(raw), nil
}

// granted returns the value of each of m's needs, by need, and refuses
// when the approval lacks one that is not optional. Only m's needs are in
// it, whatever else was granted.
func (p Approval) granted(m Manifest) (map[string]string, error) {
	out := map[string]string{}
	var missing []string
	for _, n := range m.Needs {
		v, ok := p.Grants[n.Name]
		if !ok {
			if !n.Optional {
				missing = append(missing, n.Name)
			}
			continue
		}
		if n.Kind == "secret" {
			s, err := readSecret(v)
			if err != nil {
				return nil, fmt.Errorf("plugins: plugin %q: secret %q: %w", p.Name, n.Name, err)
			}
			v = s
		}
		out[n.Name] = v
	}
	if len(missing) > 0 {
		return nil, fmt.Errorf("%w: plugin %q needs %v, which no admin granted", ErrNotApproved, p.Name, missing)
	}
	return out, nil
}

// readSecret reads a secret from a file only its owner may read.
func readSecret(path string) (string, error) {
	if !filepath.IsAbs(path) {
		return "", fmt.Errorf("%w: a secret's file is an absolute path", ErrInvalid)
	}
	f, err := os.Open(path) //nolint:gosec // the admin names the file
	if err != nil {
		return "", err
	}
	defer func() { _ = f.Close() }()
	st, err := f.Stat()
	if err != nil {
		return "", err
	}
	if st.Mode().Perm()&0o077 != 0 {
		return "", fmt.Errorf("%w: %s can be read by others than its owner", ErrInvalid, path)
	}
	b, err := io.ReadAll(io.LimitReader(f, 64<<10))
	if err != nil {
		return "", err
	}
	return string(trimNewline(b)), nil
}

func trimNewline(b []byte) []byte {
	for len(b) > 0 && (b[len(b)-1] == '\n' || b[len(b)-1] == '\r') {
		b = b[:len(b)-1]
	}
	return b
}
