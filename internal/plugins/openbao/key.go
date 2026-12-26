package openbao

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Key is a model account's key as OpenBao gave it.
type Key struct {
	Value string
	// ID and Holds, how long it works from when it was read, are set for a
	// key an engine made on demand, and empty for one kept in a key/value
	// store.
	ID    string
	Holds time.Duration
}

// Keys reads model accounts' keys for a plugin that calls models itself,
// with a token of its own.
type Keys struct{ bao *client }

// NewKeys returns a Keys on the OpenBao at address, https, or http on a
// loopback address.
func NewKeys(address, token string) (*Keys, error) {
	bao, err := newClient(address, token)
	if err != nil {
		return nil, err
	}
	return &Keys{bao: bao}, nil
}

// KeyPath reports whether path is one Read takes: never one of OpenBao's
// own.
func KeyPath(path string) bool { return enginePath(path) }

// Read reads the key at path: field of what an engine makes there, such as
// openai/creds/broker, or of a secret in a key/value store of version 2,
// such as secret/data/models/openai.
func (k *Keys) Read(ctx context.Context, path, field string) (Key, error) {
	if !enginePath(path) {
		return Key{}, fmt.Errorf("openbao: %q is not a path a key is read from", path)
	}
	var out struct {
		LeaseID       string         `json:"lease_id"`
		LeaseDuration int64          `json:"lease_duration"`
		Data          map[string]any `json:"data"`
	}
	if err := k.bao.do(ctx, "GET", path, "", nil, &out); err != nil {
		return Key{}, err
	}
	fields := out.Data
	key := Key{ID: out.LeaseID}
	if key.ID != "" {
		key.Holds = time.Duration(out.LeaseDuration) * time.Second
	} else if stored, ok := fields["data"].(map[string]any); ok {
		fields = stored
	}
	var ok bool
	if key.Value, ok = fields[field].(string); !ok || key.Value == "" {
		return key, fmt.Errorf("openbao: %s has no text field %q", path, field)
	}
	return key, nil
}

// Revoke ends a key that an engine made. One from a key/value store has
// nothing to end.
func (k *Keys) Revoke(ctx context.Context, key Key) error {
	if key.ID == "" {
		return nil
	}
	if !pathPattern.MatchString(key.ID) {
		return errors.New("openbao: not a key's id")
	}
	return k.bao.do(ctx, "PUT", "sys/leases/revoke/"+key.ID, "", nil, nil)
}
