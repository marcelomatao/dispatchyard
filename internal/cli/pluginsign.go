package cli

import (
	"cmp"
	"context"
	"crypto/ed25519"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/marcelomatao/dispatchyard/internal/plugins"
)

const pluginsUsage = `usage: dispatchyard plugins keygen --out DIR/NAME.key
       dispatchyard plugins sign --key FILE [--manifest FILE] [--out FILE] PROGRAM
       dispatchyard plugins verify --publisher-key FILE PROGRAM
       dispatchyard plugins serve --plugins-file FILE --name NAME --socket PATH

keygen makes a publisher's key pair: the private key in NAME.key, readable
by its owner only, and the public key in NAME.pub beside it. It prints the
publishers entry for a plugins file and the key's fingerprint; compare the
fingerprint with the admin's before they trust it.

sign signs PROGRAM with the manifest beside it, PROGRAM.manifest.json, or
the one --manifest names, and writes PROGRAM.sig, or the file --out names.
Ship the manifest beside the program under that name, byte for byte.

verify checks PROGRAM, its manifest and its signature, beside it, against a
publisher's public key, as the broker will, and prints what it needs.

serve checks and starts one approved plugin away from its broker, as in a
container of its own, and serves it on a unix socket. The broker's own
plugins file then names that socket and holds none of the plugin's grants.
`

// runPlugins runs the plugins commands.
func runPlugins(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	if len(args) > 0 {
		switch args[0] {
		case "keygen":
			return runPluginsKeygen(args[1:], stdout, stderr)
		case "sign":
			return runPluginsSign(args[1:], stdout, stderr)
		case "verify":
			return runPluginsVerify(args[1:], stdout, stderr)
		case "serve":
			return runPluginsServe(ctx, args[1:], stderr)
		case "sandbox":
			return runPluginsSandbox(args[1:], stderr)
		}
	}
	printf(stderr, "%s", pluginsUsage)
	return 2
}

// pluginsFlags parses one plugins command's flags and wants args
// arguments; ok false carries the exit code.
func pluginsFlags(name string, args []string, want int, stderr io.Writer, add func(*flag.FlagSet)) (*flag.FlagSet, int, bool) {
	fs := flag.NewFlagSet("dispatchyard plugins "+name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		printf(stderr, "%s\nFlags of %s:\n", pluginsUsage, name)
		fs.PrintDefaults()
	}
	add(fs)
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil, 0, false
		}
		return nil, 2, false
	}
	if fs.NArg() != want {
		printf(stderr, "dispatchyard plugins %s: want %d argument(s), got %d\n\n", name, want, fs.NArg())
		fs.Usage()
		return nil, 2, false
	}
	return fs, 0, true
}

func runPluginsKeygen(args []string, stdout, stderr io.Writer) int {
	var out string
	_, code, ok := pluginsFlags("keygen", args, 0, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&out, "out", "", "the private key `file` to write, DIR/NAME.key; NAME.pub goes beside it")
	})
	if !ok {
		return code
	}
	name, named := strings.CutSuffix(filepath.Base(out), ".key")
	if out == "" || !named || name == "" {
		printf(stderr, "dispatchyard plugins keygen: name the key file DIR/NAME.key with --out\n")
		return 2
	}
	pubPath := filepath.Join(filepath.Dir(out), name+".pub")
	if _, err := os.Lstat(pubPath); err == nil {
		printf(stderr, "dispatchyard plugins keygen: %s is there already; it is not replaced\n", pubPath)
		return 1
	}
	pub, err := plugins.GenerateKey(out)
	if err != nil {
		printf(stderr, "dispatchyard plugins keygen: %v\n", err)
		return 1
	}
	text := plugins.PublicKeyText(pub)
	if err := os.WriteFile(pubPath, []byte(text+"\n"), 0o644); err != nil { //nolint:gosec // a public key
		printf(stderr, "dispatchyard plugins keygen: %v\n", err)
		return 1
	}
	printf(stdout, "private key: %s (mode 0600; keep it off the brokers)\npublic key:  %s\n"+
		"fingerprint: %s\npublishers entry for a plugins file:\n  {\"name\": %q, \"key\": %q}\n",
		out, pubPath, plugins.Fingerprint(pub), name, text)
	return 0
}

func runPluginsSign(args []string, stdout, stderr io.Writer) int {
	var keyFile, manifestFile, out string
	fs, code, ok := pluginsFlags("sign", args, 1, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&keyFile, "key", "", "the publisher's private key `file`, from plugins keygen")
		fs.StringVar(&manifestFile, "manifest", "", "the manifest `file`; PROGRAM.manifest.json if empty")
		fs.StringVar(&out, "out", "", "the signature `file` to write; PROGRAM.sig if empty")
	})
	if !ok {
		return code
	}
	if keyFile == "" {
		printf(stderr, "dispatchyard plugins sign: name the private key with --key\n")
		return 2
	}
	program := fs.Arg(0)
	manifestFile, out = cmp.Or(manifestFile, program+".manifest.json"), cmp.Or(out, program+".sig")
	key, err := plugins.LoadKey(keyFile)
	if err != nil {
		printf(stderr, "dispatchyard plugins sign: %v\n", err)
		return 1
	}
	prog, manifest, m, err := readPlugin(program, manifestFile)
	if err != nil {
		printf(stderr, "dispatchyard plugins sign: %v\n", err)
		return 1
	}
	if err := os.WriteFile(out, []byte(plugins.Sign(key, prog, manifest)+"\n"), 0o644); err != nil { //nolint:gosec // a signature
		printf(stderr, "dispatchyard plugins sign: %v\n", err)
		return 1
	}
	pub, _ := key.Public().(ed25519.PublicKey) // always an ed25519.PublicKey
	printf(stdout, "signed %s %s (%s) by %s\nsignature: %s\n", m.Name, m.Version, m.Kind, plugins.Fingerprint(pub), out)
	return 0
}

func runPluginsVerify(args []string, stdout, stderr io.Writer) int {
	var pubFile string
	fs, code, ok := pluginsFlags("verify", args, 1, stderr, func(fs *flag.FlagSet) {
		fs.StringVar(&pubFile, "publisher-key", "", "the publisher's public key `file`, NAME.pub")
	})
	if !ok {
		return code
	}
	program := fs.Arg(0)
	b, err := os.ReadFile(pubFile) //nolint:gosec // the admin names the file
	if err != nil {
		printf(stderr, "dispatchyard plugins verify: name the publisher's NAME.pub with --publisher-key: %v\n", err)
		return 2
	}
	pub, err := plugins.ParsePublicKey(strings.TrimSpace(string(b)))
	if err != nil {
		printf(stderr, "dispatchyard plugins verify: %s holds no public key\n", pubFile)
		return 1
	}
	prog, manifest, _, err := readPlugin(program, program+".manifest.json")
	if err != nil {
		printf(stderr, "dispatchyard plugins verify: %v\n", err)
		return 1
	}
	sig, _ := os.ReadFile(program + ".sig") //nolint:gosec // beside the program; none is unsigned
	m, err := plugins.Verify([]ed25519.PublicKey{pub}, prog, manifest, string(sig))
	if err != nil {
		printf(stderr, "dispatchyard plugins verify: %s: %v\n", program, err)
		return 1
	}
	printf(stdout, "%s %s (%s) is signed by %s. It needs:\n", m.Name, m.Version, m.Kind, plugins.Fingerprint(pub))
	for _, n := range m.Needs {
		kind := "a " + n.Kind
		if n.Optional {
			kind = "an optional " + n.Kind
		}
		printf(stdout, "  %s, %s: %s\n", n.Name, kind, n.Why)
	}
	return 0
}

// readPlugin reads a program and its manifest, and checks the manifest.
func readPlugin(program, manifestFile string) (prog, manifest []byte, m plugins.Manifest, err error) {
	if prog, err = os.ReadFile(program); err != nil { //nolint:gosec // the publisher names the program
		return nil, nil, m, err
	}
	if manifest, err = os.ReadFile(manifestFile); err != nil { //nolint:gosec // beside the program, or named
		return nil, nil, m, err
	}
	if m, err = plugins.ParseManifest(manifest); err != nil {
		return nil, nil, m, fmt.Errorf("%s: %w", manifestFile, err)
	}
	return prog, manifest, m, nil
}
