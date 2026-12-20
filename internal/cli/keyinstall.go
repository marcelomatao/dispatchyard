package cli

import (
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"
)

const keysInstallUsage = `usage: dispatchyard keys install --from DIR --to DIR

Copy each key file in --from into --to, readable by the user who runs it
only (mode 0400), for a broker that refuses key files others may read.
It is for a Kubernetes init container: a Secret volume's files belong to
root and are readable by all, so the init container, running as the
broker's user, copies them into an in-memory folder the broker reads.

It copies the regular files directly in --from, following links only
inside --from and skipping the names Kubernetes starts with "..". It
refuses a folder, a link out of --from, a file over 64 KiB and a file
that is already in --to, and prints file names only, never their contents.

Flags:
`

// maxKeyFileSize bounds a key file keys install copies; every key the
// broker reads is far smaller.
const maxKeyFileSize = 64 << 10

// runKeysInstall runs keys install.
func runKeysInstall(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dispatchyard keys install", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		printf(stderr, "%s", keysInstallUsage)
		fs.PrintDefaults()
	}
	from := fs.String("from", "", "the `folder` holding the key files, such as a Secret volume")
	to := fs.String("to", "", "the `folder` to copy them into")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	switch {
	case fs.NArg() > 0:
		printf(stderr, "dispatchyard keys install: unexpected argument %q\n\n", fs.Arg(0))
	case *from == "" || *to == "":
		printf(stderr, "dispatchyard keys install: name both folders with --from and --to\n\n")
	default:
		names, err := installKeys(*from, *to)
		if err != nil {
			printf(stderr, "dispatchyard keys install: %v\n", err)
			return 1
		}
		printf(stdout, "copied %s to %s, mode 0400\n", strings.Join(names, ", "), *to)
		return 0
	}
	fs.Usage()
	return 2
}

// installKeys copies the key files in from into to and returns their names.
// os.Root keeps every open inside its folder, links included.
func installKeys(from, to string) ([]string, error) {
	src, err := os.OpenRoot(from)
	if err != nil {
		return nil, err
	}
	defer src.Close() //nolint:errcheck // read only
	dst, err := os.OpenRoot(to)
	if err != nil {
		return nil, err
	}
	defer dst.Close() //nolint:errcheck // each file is closed and checked below
	entries, err := os.ReadDir(from)
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if strings.HasPrefix(e.Name(), "..") {
			continue // the Secret volume's own folders and links
		}
		if err := copyKey(src, dst, e.Name()); err != nil {
			return names, err
		}
		names = append(names, e.Name())
	}
	if len(names) == 0 {
		return nil, fmt.Errorf("%s holds no key files", from)
	}
	return names, nil
}

// copyKey copies the file name from src to dst with mode 0400.
func copyKey(src, dst *os.Root, name string) (err error) {
	in, err := src.Open(name)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	defer in.Close() //nolint:errcheck // read only
	info, err := in.Stat()
	switch {
	case err != nil:
		return fmt.Errorf("%s: %w", name, err)
	case !info.Mode().IsRegular():
		return fmt.Errorf("%s is not a regular file", name)
	case info.Size() > maxKeyFileSize:
		return fmt.Errorf("%s is over %d bytes", name, maxKeyFileSize)
	}
	body, err := io.ReadAll(io.LimitReader(in, maxKeyFileSize+1))
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	if len(body) > maxKeyFileSize {
		return fmt.Errorf("%s is over %d bytes", name, maxKeyFileSize)
	}
	out, err := dst.OpenFile(name, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o400)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	defer func() {
		if cerr := out.Close(); err == nil && cerr != nil {
			err = fmt.Errorf("%s: %w", name, cerr)
		}
	}()
	if _, err := out.Write(body); err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	return nil
}
