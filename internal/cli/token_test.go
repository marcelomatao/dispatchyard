package cli

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func testToken() storedToken {
	return storedToken{
		Issuer: "https://id.example.test", ClientID: "dispatchyard", Broker: "https://dy.example.test",
		IDToken: "header.payload.signature", Name: "ada@example.test",
		Expiry:   time.Date(2026, 12, 18, 11, 0, 0, 0, time.UTC),
		AuthTime: time.Date(2026, 12, 18, 10, 0, 0, 0, time.UTC),
	}
}

// The token is kept for its owner only: the file 0600 in a folder 0700,
// made when missing, and read back as it was saved.
func TestTokenSaveAndLoad(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config", "dispatchyard", "token.json")
	want := testToken()
	if err := saveToken(path, want); err != nil {
		t.Fatal(err)
	}
	for p, mode := range map[string]os.FileMode{path: 0o600, filepath.Dir(path): 0o700} {
		info, err := os.Stat(p)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != mode {
			t.Errorf("%s has mode %#o, want %#o", p, info.Mode().Perm(), mode)
		}
	}
	got, err := loadToken(path)
	if err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Errorf("loadToken() = %+v, want %+v", got, want)
	}

	// Saving again replaces it, and leaves no other file beside it.
	want.IDToken = "another.token.value"
	if err := saveToken(path, want); err != nil {
		t.Fatal(err)
	}
	if got, err := loadToken(path); err != nil || got.IDToken != want.IDToken {
		t.Errorf("loadToken() after a second save = %+v, %v", got, err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 {
		t.Errorf("the folder holds %v (%v), want the token file alone", entries, err)
	}
}

// A token file that others may read, or that is not a plain file, is not
// used: someone else may have read or planted it.
func TestTokenLoadRefuses(t *testing.T) {
	dir := t.TempDir()
	saved := filepath.Join(dir, "saved.json")
	if err := saveToken(saved, testToken()); err != nil {
		t.Fatal(err)
	}
	wide := filepath.Join(dir, "wide.json")
	data, err := os.ReadFile(saved)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(wide, data, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(wide, 0o644); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link.json")
	if err := os.Symlink(saved, link); err != nil {
		t.Fatal(err)
	}
	big := filepath.Join(dir, "big.json")
	if err := os.WriteFile(big, []byte(`{"id_token":"`+strings.Repeat("x", maxTokenFile)+`"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	unknown := filepath.Join(dir, "unknown.json")
	if err := os.WriteFile(unknown, []byte(`{"id_token":"x","refresh_token":"y"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name, path, want string
	}{
		{name: "readable by others", path: wide, want: "chmod 600"},
		{name: "a symlink", path: link, want: "not a regular file"},
		{name: "too big", path: big, want: "over"},
		{name: "unknown field", path: unknown, want: "refresh_token"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := loadToken(tt.path)
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Errorf("loadToken() = %v, want an error naming %q", err, tt.want)
			}
		})
	}
}

// With no token yet, the error says to sign in.
func TestTokenLoadMissing(t *testing.T) {
	_, err := loadToken(filepath.Join(t.TempDir(), "token.json"))
	if !errors.Is(err, errNotSignedIn) || !strings.Contains(err.Error(), "dispatchyard login") {
		t.Errorf("loadToken() = %v, want errNotSignedIn saying to run dispatchyard login", err)
	}
}

// The token lives in the user's config folder: where XDG_CONFIG_HOME says
// on Linux, and under HOME on macOS, which ignores XDG_CONFIG_HOME.
func TestTokenPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("HOME", dir)
	config, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(config, dir) {
		t.Fatalf("os.UserConfigDir() = %q, not under the test's folder %q", config, dir)
	}
	got, err := tokenPath()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(config, "dispatchyard", "token.json"); got != want {
		t.Errorf("tokenPath() = %q, want %q", got, want)
	}
}
