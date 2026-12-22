package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/checkpoint"
)

// checkpointCopyFile is the JSON form of the checkpoint copy file.
type checkpointCopyFile struct {
	Endpoint            string `json:"endpoint"`
	Region              string `json:"region"`
	Bucket              string `json:"bucket"`
	AccessKeyID         string `json:"access_key_id"`
	SecretAccessKeyFile string `json:"secret_access_key_file"`
	LockDays            int    `json:"lock_days"`
}

// maxLockDays is the longest lock the file may ask for: a hundred years.
const maxLockDays = 36500

// LoadCheckpointCopy reads, from the JSON file at path, where the broker
// copies its signed checkpoints, each locked so that no one can overwrite
// or delete it before the lock ends, and returns false when path is empty.
// The file is an object with the keys "endpoint" (the object store's URL,
// https unless on loopback; empty for AWS itself), "region", "bucket" (made
// with object lock turned on), "access_key_id", "secret_access_key_file" (a
// file readable by its owner only) and "lock_days". Unknown keys are an
// error, which wraps ErrInvalid. No error shows the secret.
func LoadCheckpointCopy(path string) (checkpoint.LockedCopyOptions, bool, error) {
	if path == "" {
		return checkpoint.LockedCopyOptions{}, false, nil
	}
	b, err := readSmallFile(path)
	if err != nil {
		return checkpoint.LockedCopyOptions{}, false, err
	}
	where := "checkpoint_copy_file " + path
	var f checkpointCopyFile
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&f); err != nil {
		return checkpoint.LockedCopyOptions{}, false, fmt.Errorf("%w: %s: %w", ErrInvalid, where, err)
	}
	var p problems
	if f.Endpoint != "" {
		checkStoreEndpoint(&p, where, f.Endpoint)
	}
	for _, field := range []struct{ name, value string }{
		{"region", f.Region}, {"bucket", f.Bucket}, {"access_key_id", f.AccessKeyID},
		{"secret_access_key_file", f.SecretAccessKeyFile},
	} {
		if field.value == "" {
			p.invalidf("%s: %s is not set", where, field.name)
		}
	}
	if f.LockDays < 1 || f.LockDays > maxLockDays {
		p.invalidf("%s: lock_days is %d; give 1 to %d days", where, f.LockDays, maxLockDays)
	}
	if len(p) > 0 {
		return checkpoint.LockedCopyOptions{}, false, errors.Join(p...)
	}
	secret, err := readSecretFile("secret_access_key_file", f.SecretAccessKeyFile)
	if err != nil {
		return checkpoint.LockedCopyOptions{}, false, err
	}
	return checkpoint.LockedCopyOptions{
		Endpoint: f.Endpoint, Region: f.Region, Bucket: f.Bucket, AccessKeyID: f.AccessKeyID,
		SecretAccessKey: secret.Reveal(), Lock: time.Duration(f.LockDays) * 24 * time.Hour,
	}, true, nil
}

// checkStoreEndpoint checks an object store's URL: https, or http on a
// loopback address, with no path, query or credentials.
func checkStoreEndpoint(p *problems, where, endpoint string) {
	u, err := url.Parse(endpoint)
	if err != nil || u.Host == "" || u.User != nil || (u.Path != "" && u.Path != "/") || u.RawQuery != "" {
		p.invalidf("%s: endpoint %q is not a URL of the form https://host[:port]", where, endpoint)
		return
	}
	if u.Scheme == "https" {
		return
	}
	if ip := net.ParseIP(u.Hostname()); u.Scheme == "http" && (u.Hostname() == "localhost" || (ip != nil && ip.IsLoopback())) {
		return
	}
	p.unsafef("%s: endpoint %q is not https: the store's keys and the checkpoints would cross the network in the clear",
		where, endpoint)
}
