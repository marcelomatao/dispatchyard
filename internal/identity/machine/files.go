package machine

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"
)

// GenerateCAFiles makes a new CA for td, valid from now for ttl, and
// writes its certificate to certPath, readable by all, and its key to
// keyPath, readable by its owner only. It refuses to replace either file:
// a new CA would end every machine's certificate.
func GenerateCAFiles(certPath, keyPath string, td spiffeid.TrustDomain, now time.Time, ttl time.Duration) error {
	if td.IsZero() || ttl <= 0 {
		return fmt.Errorf("%w: a CA needs a trust domain and a life", ErrInvalid)
	}
	for _, p := range []string{certPath, keyPath} {
		if _, err := os.Lstat(p); !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("%w: %s exists; a new CA would end every machine's certificate", ErrInvalid, p)
		}
	}
	cert, key, err := GenerateCA(td, now, ttl)
	if err != nil {
		return err
	}
	if err := writeNew(keyPath, key, 0o600); err != nil {
		return err
	}
	if err := writeNew(certPath, cert, 0o644); err != nil {
		return errors.Join(err, os.Remove(keyPath))
	}
	return nil
}

// writeNew creates path with exactly perm, whatever the umask, and data,
// refusing an existing file. A file it made but could not finish is
// removed.
func writeNew(path string, data []byte, perm fs.FileMode) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, perm) //nolint:gosec // the operator names the files
	if err != nil {
		return fmt.Errorf("machine: create %s: %w", path, err)
	}
	err = f.Chmod(perm)
	if err == nil {
		_, err = f.Write(data)
	}
	if err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return errors.Join(fmt.Errorf("machine: write %s: %w", path, err), os.Remove(path))
	}
	return nil
}
