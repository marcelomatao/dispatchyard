package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"flag"
	"io"
	"path/filepath"
	"strings"

	"github.com/marcelomatao/dispatchyard/internal/checkpoint"
)

const keysUsage = `usage: dispatchyard keys checkpoint --out DIR/ID.key

Make a new key for a cluster's brokers to sign checkpoints of the log with.
It writes the private key to ID.key, readable by its owner only, and the
public key to ID.pub beside it, and refuses to replace either. ID is the
key's id, which each checkpoint names. Name ID.key in the setting
checkpoint_key_file, and give ID.pub to whoever checks the log with
dispatchyard log verify --checkpoint-key. Compare the printed fingerprint
with theirs before they trust it.

Flags:
`

// runKeysCheckpoint runs keys checkpoint.
func runKeysCheckpoint(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dispatchyard keys checkpoint", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		printf(stderr, "%s", keysUsage)
		fs.PrintDefaults()
	}
	out := fs.String("out", "", "the private key `file` to write, DIR/ID.key; ID.pub goes beside it")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	id, ok := strings.CutSuffix(filepath.Base(*out), ".key")
	switch {
	case fs.NArg() > 0:
		printf(stderr, "dispatchyard keys checkpoint: unexpected argument %q\n\n", fs.Arg(0))
	case *out == "":
		printf(stderr, "dispatchyard keys checkpoint: name the key file with --out\n\n")
	case !ok || id == "":
		printf(stderr, "dispatchyard keys checkpoint: --out %s is not named ID.key\n\n", *out)
	default:
		return makeCheckpointKey(filepath.Dir(*out), id, stdout, stderr)
	}
	fs.Usage()
	return 2
}

// makeCheckpointKey writes the key pair id in dir and prints where the
// public key is and its fingerprint.
func makeCheckpointKey(dir, id string, stdout, stderr io.Writer) int {
	signer, err := checkpoint.GenerateKey(dir, id)
	if errors.Is(err, checkpoint.ErrInvalid) {
		printf(stderr, "dispatchyard keys checkpoint: %v\n", err)
		return 2
	}
	if err != nil {
		printf(stderr, "dispatchyard keys checkpoint: %v\n", err)
		return 1
	}
	sum := sha256.Sum256(signer.PublicKey())
	pub := filepath.Join(dir, id+".pub")
	printf(stdout, "key id:      %s\nprivate key: %s (mode 0600; name it in checkpoint_key_file)\n"+
		"public key:  %s (give it to whoever verifies the log)\nfingerprint: sha256:%s\n",
		id, filepath.Join(dir, id+".key"), pub, hex.EncodeToString(sum[:]))
	return 0
}
