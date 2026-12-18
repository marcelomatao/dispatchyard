package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

// maxTokenFile bounds what is read from the token file. An ID token is a
// few kilobytes at most.
const maxTokenFile = 64 << 10

// errNotSignedIn is returned when there is no stored sign-in.
var errNotSignedIn = errors.New("not signed in: run dispatchyard login")

// storedToken is a person's sign-in as `dispatchyard login` keeps it: the
// ID token the provider gave them, which the commands send to the broker
// as their bearer token, and where it is good.
type storedToken struct {
	// Issuer and ClientID are the provider and client the token is from.
	Issuer   string `json:"issuer"`
	ClientID string `json:"client_id"`
	// Broker is the broker's https address, when login was given one.
	Broker  string `json:"broker,omitempty"`
	IDToken string `json:"id_token"`
	// Name is who the token names, as the broker shows them.
	Name string `json:"name"`
	// Expiry is when the token expires, and AuthTime when the person
	// signed in at the provider.
	Expiry   time.Time `json:"expiry"`
	AuthTime time.Time `json:"auth_time"`
}

// tokenPath returns where the token is kept: token.json in the
// dispatchyard folder of the user's config folder.
func tokenPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", fmt.Errorf("find the config folder: %w", err)
	}
	return filepath.Join(dir, "dispatchyard", "token.json"), nil
}

// saveToken writes t to path for its owner only: the file with mode 0600,
// in a folder made with mode 0700 when missing. It writes a new file and
// renames it over the old one, so a reader never sees half a token.
func saveToken(path string, t storedToken) (err error) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return fmt.Errorf("save the sign-in: %w", err)
	}
	data, err := json.MarshalIndent(t, "", "  ")
	if err != nil {
		return fmt.Errorf("save the sign-in: %w", err)
	}
	f, err := os.CreateTemp(dir, ".token-*.json") // mode 0600
	if err != nil {
		return fmt.Errorf("save the sign-in: %w", err)
	}
	defer func() {
		if err != nil {
			_ = os.Remove(f.Name()) // the error that matters is err
		}
	}()
	_, werr := f.Write(append(data, '\n'))
	if err := errors.Join(werr, f.Chmod(0o600), f.Sync(), f.Close()); err != nil {
		return fmt.Errorf("save the sign-in: %w", err)
	}
	if err := os.Rename(f.Name(), path); err != nil {
		return fmt.Errorf("save the sign-in: %w", err)
	}
	return nil
}

// loadToken reads the token at path. It refuses a file that is not a
// regular file, or that group or others may use, since someone else may
// then have read or planted it; and it returns an error wrapping
// errNotSignedIn when there is none.
func loadToken(path string) (storedToken, error) {
	info, err := os.Lstat(path)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return storedToken{}, errNotSignedIn
	case err != nil:
		return storedToken{}, fmt.Errorf("read the sign-in: %w", err)
	case !info.Mode().IsRegular():
		return storedToken{}, fmt.Errorf("the sign-in file %s is not a regular file", path)
	case info.Mode().Perm()&0o077 != 0:
		return storedToken{}, fmt.Errorf("the sign-in file %s has mode %#o; run chmod 600 on it, "+
			"or sign in again with dispatchyard login", path, info.Mode().Perm())
	}
	f, err := os.Open(path) //nolint:gosec // the path is the user's own config folder
	if err != nil {
		return storedToken{}, fmt.Errorf("read the sign-in: %w", err)
	}
	defer f.Close() //nolint:errcheck // read only
	data, err := io.ReadAll(io.LimitReader(f, maxTokenFile+1))
	switch {
	case err != nil:
		return storedToken{}, fmt.Errorf("read the sign-in: %w", err)
	case len(data) > maxTokenFile:
		return storedToken{}, fmt.Errorf("the sign-in file %s is over %d bytes", path, maxTokenFile)
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	var t storedToken
	if err := dec.Decode(&t); err != nil {
		return storedToken{}, fmt.Errorf("the sign-in file %s: %w", path, err)
	}
	return t, nil
}
