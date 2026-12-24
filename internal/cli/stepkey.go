package cli

import (
	"errors"
	"flag"
	"io"

	"github.com/marcelomatao/dispatchyard/internal/plugins"
)

const stepKeyUsage = `usage: dispatchyard keys step --out FILE

Make a new key for an agent to sign its steps with, so that a runner runs
only what the agent sent. It writes the private key to FILE, readable by its
owner only, and refuses to replace a file that is there. Keep it where the
agent's steps are sent from, and give it to dispatchyard exec as --step-key.
It prints the public key as a line for the runner's step_keys grant.

Flags:
`

// runKeysStep runs keys step.
func runKeysStep(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dispatchyard keys step", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		printf(stderr, "%s", stepKeyUsage)
		fs.PrintDefaults()
	}
	out := fs.String("out", "", "the private key `file` to write")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	if fs.NArg() > 0 || *out == "" {
		printf(stderr, "dispatchyard keys step: name the key file with --out, and nothing else\n\n")
		fs.Usage()
		return 2
	}
	pub, err := plugins.GenerateKey(*out)
	if err != nil {
		printf(stderr, "dispatchyard keys step: %v\n", err)
		return 1
	}
	printf(stdout, "private key: %s (mode 0600; give it to exec as --step-key)\nfingerprint: %s\n"+
		"step_keys line, with your customer's id in place of CUSTOMER:\nCUSTOMER=%s\n",
		*out, plugins.Fingerprint(pub), plugins.PublicKeyText(pub))
	return 0
}
