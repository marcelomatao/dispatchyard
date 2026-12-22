package cli

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"flag"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
)

const machineCAUsage = `usage: dispatchyard keys machine-ca --trust-domain NAME --out DIR

Make the certificate authority a cluster's brokers issue machines'
certificates with. It writes DIR/machine-ca.crt and DIR/machine-ca.key,
the key readable by its owner only, and refuses to replace either: a new
CA ends every machine's certificate. Name them in the settings
machine_ca_cert_file and machine_ca_key_file of every broker. Machines'
SPIFFE IDs are spiffe://NAME/customer/CUSTOMER/machine/MACHINE.

Flags:
`

// runKeysMachineCA runs keys machine-ca.
func runKeysMachineCA(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dispatchyard keys machine-ca", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		printf(stderr, "%s", machineCAUsage)
		fs.PrintDefaults()
	}
	name := fs.String("trust-domain", "", "the trust `name` of the machines' SPIFFE IDs, such as dy.example.com")
	out := fs.String("out", "", "the `folder` to write machine-ca.crt and machine-ca.key in")
	years := fs.Int("years", 5, "how many `years` the CA lasts; no machine's certificate outlasts it")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	td, tdErr := spiffeid.TrustDomainFromString(*name)
	switch {
	case fs.NArg() > 0:
		printf(stderr, "dispatchyard keys machine-ca: unexpected argument %q\n\n", fs.Arg(0))
	case *out == "":
		printf(stderr, "dispatchyard keys machine-ca: name the folder with --out\n\n")
	case *name == "" || tdErr != nil:
		printf(stderr, "dispatchyard keys machine-ca: --trust-domain is not a trust domain name, "+
			"lower-case letters, digits, dots, dashes and underscores\n\n")
	case *years < 1 || *years > 30:
		printf(stderr, "dispatchyard keys machine-ca: --years must be 1 to 30\n\n")
	default:
		return makeMachineCA(*out, td, *years, stdout, stderr)
	}
	fs.Usage()
	return 2
}

func makeMachineCA(dir string, td spiffeid.TrustDomain, years int, stdout, stderr io.Writer) int {
	cert, key := filepath.Join(dir, "machine-ca.crt"), filepath.Join(dir, "machine-ca.key")
	now := time.Now()
	if err := machine.GenerateCAFiles(cert, key, td, now, now.AddDate(years, 0, 0).Sub(now)); err != nil {
		printf(stderr, "dispatchyard keys machine-ca: %v\n", err)
		if errors.Is(err, machine.ErrInvalid) {
			return 2
		}
		return 1
	}
	b, err := os.ReadFile(cert) //nolint:gosec // the file it just wrote
	if err != nil {
		printf(stderr, "dispatchyard keys machine-ca: %v\n", err)
		return 1
	}
	blk, _ := pem.Decode(b)
	sum := sha256.Sum256(blk.Bytes)
	printf(stdout, "trust domain: %s\ncertificate:  %s (name it in machine_ca_cert_file)\n"+
		"private key:  %s (mode 0600; name it in machine_ca_key_file)\nfingerprint:  sha256:%s\n",
		td.Name(), cert, key, hex.EncodeToString(sum[:]))
	return 0
}
