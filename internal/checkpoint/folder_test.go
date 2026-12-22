package checkpoint

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func newTestFolderStore(t *testing.T, dir string) *FolderStore {
	t.Helper()
	s, err := NewFolderStore(dir)
	if err != nil {
		t.Fatalf("new folder store: %v", err)
	}
	return s
}

func TestFolderStore(t *testing.T) {
	testStoreConformance(t, func(t *testing.T) Store { return newTestFolderStore(t, t.TempDir()) })
}

// checkpointFiles returns every file under dir, by path relative to it.
func checkpointFiles(t *testing.T, dir string) map[string]os.FileInfo {
	t.Helper()
	files := make(map[string]os.FileInfo)
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		files[rel] = info
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestFolderStoreWritesOneOwnerOnlyFilePerCheckpoint(t *testing.T) {
	dir := t.TempDir()
	s := newTestFolderStore(t, dir)
	for _, seq := range []uint64{3, 40} {
		if err := s.Append(t.Context(), rawCheckpoint(seq)); err != nil {
			t.Fatal(err)
		}
	}
	files := checkpointFiles(t, dir)
	if len(files) != 2 {
		t.Fatalf("files = %v, want two (and no temp files left)", files)
	}
	for name, info := range files {
		if perm := info.Mode().Perm(); perm != 0o600 {
			t.Errorf("%s has mode %#o, want 0600", name, perm)
		}
		if !strings.HasSuffix(name, ".ckpt") || strings.Contains(filepath.Base(name), "tmp") {
			t.Errorf("unexpected file name %s", name)
		}
	}
	info, err := os.Stat(filepath.Dir(filepath.Join(dir, firstKey(files))))
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o700 {
		t.Errorf("customer folder has mode %#o, want 0700", perm)
	}
}

func firstKey(m map[string]os.FileInfo) string {
	for k := range m {
		return k
	}
	return ""
}

func TestFolderStoreSurvivesReopening(t *testing.T) {
	dir := t.TempDir()
	if err := newTestFolderStore(t, dir).Append(t.Context(), rawCheckpoint(12)); err != nil {
		t.Fatal(err)
	}
	reopened := newTestFolderStore(t, dir)
	latest, ok, err := reopened.Latest(t.Context(), acme)
	if err != nil || !ok || latest.Anchor != testAnchor(12) {
		t.Fatalf("latest after reopening = %+v, %v, %v; want seq 12", latest, ok, err)
	}
	if err := reopened.Append(t.Context(), rawCheckpoint(12)); !errors.Is(err, ErrStale) {
		t.Errorf("append seq 12 again after reopening: err = %v, want ErrStale", err)
	}
}

func TestFolderStoreRefusesAFileThatDisagreesWithItsName(t *testing.T) {
	cases := map[string]func(dir, file string) error{
		"seq in the file differs": func(_, file string) error {
			return os.WriteFile(file, rawCheckpoint(8).MarshalBinary(), 0o600)
		},
		"customer in the file differs": func(_, file string) error {
			cp := rawCheckpoint(5)
			cp.Customer = "c-other"
			return os.WriteFile(file, cp.MarshalBinary(), 0o600)
		},
		"damaged file": func(_, file string) error {
			return os.WriteFile(file, []byte("dispatchyard checkpoint v1 broken"), 0o600)
		},
		"oversized file": func(_, file string) error {
			return os.WriteFile(file, make([]byte, 64<<10), 0o600)
		},
	}
	for name, damage := range cases {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := newTestFolderStore(t, dir)
			if err := s.Append(t.Context(), rawCheckpoint(5)); err != nil {
				t.Fatal(err)
			}
			file := filepath.Join(dir, firstKey(checkpointFiles(t, dir)))
			if err := damage(dir, file); err != nil {
				t.Fatal(err)
			}
			if _, err := s.List(t.Context(), acme); !errors.Is(err, ErrMalformed) {
				t.Errorf("list: err = %v, want ErrMalformed", err)
			}
		})
	}
}

func TestFolderStoreIgnoresOtherFiles(t *testing.T) {
	dir := t.TempDir()
	s := newTestFolderStore(t, dir)
	if err := s.Append(t.Context(), rawCheckpoint(2)); err != nil {
		t.Fatal(err)
	}
	custDir := filepath.Dir(filepath.Join(dir, firstKey(checkpointFiles(t, dir))))
	for _, name := range []string{".tmp-123", "notes.txt"} {
		if err := os.WriteFile(filepath.Join(custDir, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	list, err := s.List(t.Context(), acme)
	if err != nil || len(list) != 1 {
		t.Errorf("list = %v, %v; want the one checkpoint", list, err)
	}
}

func TestFolderStoreKeepsUnsafeCustomerIDsInsideItsFolder(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "store")
	s := newTestFolderStore(t, dir)
	cp := rawCheckpoint(1)
	cp.Customer = "../../escape"
	if err := s.Append(t.Context(), cp); err != nil {
		t.Fatal(err)
	}
	outside := checkpointFiles(t, root)
	for name := range outside {
		if !strings.HasPrefix(name, "store"+string(filepath.Separator)) {
			t.Errorf("file %s written outside the store's folder", name)
		}
	}
	list, err := s.List(t.Context(), "../../escape")
	if err != nil || len(list) != 1 {
		t.Errorf("list = %v, %v; want the one checkpoint", list, err)
	}
}

// Latest reads only the newest file, so a broker that looks every few
// seconds does not read its whole history each time: a damaged older file
// fails List, which Verify uses, but not Latest. A damaged newest file
// fails both.
func TestFolderStoreLatestReadsOnlyTheNewestFile(t *testing.T) {
	dir := t.TempDir()
	s := newTestFolderStore(t, dir)
	for _, seq := range []uint64{3, 7, 12} {
		if err := s.Append(t.Context(), rawCheckpoint(seq)); err != nil {
			t.Fatal(err)
		}
	}
	customerDir := s.customerDir(acme)
	if err := os.WriteFile(filepath.Join(customerDir, fileName(3)), []byte("damaged"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.List(t.Context(), acme); !errors.Is(err, ErrMalformed) {
		t.Errorf("list: err = %v, want ErrMalformed", err)
	}
	latest, ok, err := s.Latest(t.Context(), acme)
	if err != nil || !ok || latest.Anchor != testAnchor(12) {
		t.Errorf("latest = %+v, %v, %v; want the checkpoint at seq 12", latest.Anchor, ok, err)
	}
	if err := os.WriteFile(filepath.Join(customerDir, fileName(12)), rawCheckpoint(7).MarshalBinary(), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Latest(t.Context(), acme); !errors.Is(err, ErrMalformed) {
		t.Errorf("latest of a file that disagrees with its name: err = %v, want ErrMalformed", err)
	}
}
