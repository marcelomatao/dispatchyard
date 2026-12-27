package cli

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
)

// homeEnv names the environment variable that holds the folder of the
// broker that dispatchyard up runs, for when --home is not given.
const homeEnv = "DISPATCHYARD_HOME"

// maxSocketPath is the longest path of a Unix socket that every system the
// broker runs on takes: macOS's limit, with room for the closing zero.
const maxSocketPath = 103

// home is the folder of the broker that dispatchyard up runs: its log and
// keys, its settings and its sockets.
type home string

// findHome is the home a flag names, or the environment, or .dispatchyard
// in the user's own folder.
func findHome(fromFlag string) (home, error) {
	dir := fromFlag
	if dir == "" {
		dir = os.Getenv(homeEnv)
	}
	if dir == "" {
		return usualHome()
	}
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}
	return home(dir), nil
}

// usualHome is the home where neither a flag nor the environment names one.
func usualHome() (home, error) {
	user, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("find your home folder: %w; name a folder with --home", err)
	}
	return home(filepath.Join(user, ".dispatchyard")), nil
}

func (h home) settings() string    { return filepath.Join(string(h), "settings.json") }
func (h home) log() string         { return filepath.Join(string(h), "broker.log") }
func (h home) adminSocket() string { return filepath.Join(string(h), "run", "admin.sock") }
func (h home) mcpSocket() string   { return filepath.Join(string(h), "run", "mcp.sock") }

// make makes h for this user alone, or checks that one there is.
func (h home) make() error {
	if n := len(h.adminSocket()); n > maxSocketPath {
		return fmt.Errorf("the folder %s is too deep: a socket's path in it has %d bytes, and a system takes up to %d; "+
			"name another with --home", string(h), n, maxSocketPath)
	}
	if err := os.MkdirAll(string(h), 0o700); err != nil {
		return err
	}
	info, err := os.Stat(string(h))
	switch {
	case err != nil:
		return err
	case !info.IsDir():
		return fmt.Errorf("%s is not a folder", string(h))
	case info.Mode().Perm()&0o077 != 0:
		return fmt.Errorf("other users can reach %s, which holds the broker's keys: run chmod 700 on it", string(h))
	}
	return nil
}

// upSocket returns the socket that pick names of the broker that
// dispatchyard up runs, and false where there is none.
func upSocket(pick func(home) string) (string, bool) {
	h, err := findHome("")
	if err != nil {
		return "", false
	}
	path := pick(h)
	if _, err := os.Stat(path); err != nil && errors.Is(err, os.ErrNotExist) {
		return path, false
	}
	return path, true
}
