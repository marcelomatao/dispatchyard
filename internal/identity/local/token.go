package local

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
)

const (
	// EnvAgentTokenFile names the variable that holds the path of a file
	// with an agent's token, for an agent started over stdio.
	EnvAgentTokenFile = "DISPATCHYARD_AGENT_TOKEN_FILE"
	// EnvAgentToken names the variable that holds an agent's token itself.
	EnvAgentToken = "DISPATCHYARD_AGENT_TOKEN"
	// maxTokenBytes bounds a token file; a token is far shorter.
	maxTokenBytes = 16 << 10
)

var (
	// ErrNoAgentToken is returned when neither variable gives a token.
	ErrNoAgentToken = errors.New("no agent token: set " + EnvAgentTokenFile +
		" to a file only you can read, or " + EnvAgentToken)
	// ErrTwoAgentTokens is returned when both variables are set, so which
	// token was meant is not clear.
	ErrTwoAgentTokens = errors.New("both " + EnvAgentTokenFile + " and " +
		EnvAgentToken + " are set; set one")
	// ErrUnsafeTokenFile is returned for a token file that group or others
	// have any access to.
	ErrUnsafeTokenFile = errors.New("agent token file is open to group or others")
	// ErrBadTokenFile is returned for a token file that is not a regular
	// file, is empty or is too long.
	ErrBadTokenFile = errors.New("agent token file holds no usable token")
)

// AgentToken returns the token of an agent started over stdio, from the
// environment getenv reads (os.Getenv in a real process): the contents of
// the file DISPATCHYARD_AGENT_TOKEN_FILE names, which must be a regular file
// with no access for group or others, or else DISPATCHYARD_AGENT_TOKEN.
// Surrounding white space is trimmed. Setting both is an error. No error
// shows the token.
func AgentToken(getenv func(string) string) (string, error) {
	path, value := getenv(EnvAgentTokenFile), strings.TrimSpace(getenv(EnvAgentToken))
	switch {
	case path != "" && value != "":
		return "", ErrTwoAgentTokens
	case path != "":
		return readTokenFile(path)
	case value != "":
		return value, nil
	}
	return "", ErrNoAgentToken
}

// readTokenFile reads the token in the file at path, checking the mode of
// the file it opened, not of whatever is at path a moment earlier.
func readTokenFile(path string) (string, error) {
	f, err := os.Open(path) //nolint:gosec // the path is the operator's own setting
	if err != nil {
		return "", fmt.Errorf("open the agent token file: %w", err)
	}
	// The file is only read, so closing it cannot lose anything.
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return "", fmt.Errorf("check the agent token file: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("%w: %s is not a regular file", ErrBadTokenFile, path)
	}
	if perm := info.Mode().Perm(); perm&0o077 != 0 {
		return "", fmt.Errorf("%w: %s has mode %04o, want 0600 or 0400",
			ErrUnsafeTokenFile, path, uint32(perm))
	}
	b, err := io.ReadAll(io.LimitReader(f, maxTokenBytes+1))
	if err != nil {
		return "", fmt.Errorf("read the agent token file: %w", err)
	}
	if len(b) > maxTokenBytes {
		return "", fmt.Errorf("%w: %s is longer than %d bytes", ErrBadTokenFile, path, maxTokenBytes)
	}
	token := strings.TrimSpace(string(b))
	if token == "" {
		return "", fmt.Errorf("%w: %s is empty", ErrBadTokenFile, path)
	}
	return token, nil
}
