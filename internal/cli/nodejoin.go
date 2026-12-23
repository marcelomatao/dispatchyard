package cli

import (
	"context"
	"crypto/x509"
	"errors"
	"flag"
	"io"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/marcelomatao/dispatchyard/internal/join"
)

const nodeJoinUsage = `usage: dispatchyard node join --broker https://HOST:PORT --code CODE [--dir DIR]

Join this machine to a customer with the one-time code an admin made on
the board's Join a machine page. It makes a key of its own, trades the
code and the key's request for a certificate that names the machine, and
saves both in DIR, for its owner only. The node agent renews the
certificate by itself from then on. HOST:PORT is the broker's machines'
address, its machine_listen setting.

Flags:
`

// runNodeJoin runs node join.
func runNodeJoin(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dispatchyard node join", flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		printf(stderr, "%s", nodeJoinUsage)
		fs.PrintDefaults()
	}
	broker := fs.String("broker", "", "the broker's machines' `address`, https://HOST:PORT")
	code := fs.String("code", "", "the one-time join `code`")
	dir := fs.String("dir", "/var/lib/dispatchyard/node", "the `folder` the machine's identity is kept in")
	caFile := fs.String("broker-ca", "", "a PEM `file` of the CA that issued the broker's TLS certificate; "+
		"empty trusts the system's")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	u, err := url.Parse(*broker)
	switch {
	case fs.NArg() > 0:
		printf(stderr, "dispatchyard node join: unexpected argument %q\n\n", fs.Arg(0))
	case *broker == "" || err != nil || u.Scheme != "https" || u.Host == "" || strings.Trim(u.Path, "/") != "":
		printf(stderr, "dispatchyard node join: --broker must be https://HOST:PORT\n\n")
	case *code == "":
		printf(stderr, "dispatchyard node join: give the join code with --code\n\n")
	default:
		return nodeJoin(ctx, u, *code, *dir, *caFile, stdout, stderr)
	}
	fs.Usage()
	return 2
}

func nodeJoin(ctx context.Context, broker *url.URL, code, dir, caFile string, stdout, stderr io.Writer) int {
	if _, err := os.Stat(filepath.Join(dir, join.IdentityFile)); !errors.Is(err, fs.ErrNotExist) {
		printf(stderr, "dispatchyard node join: %s already holds a machine's identity; "+
			"remove it first to join again\n", dir)
		return 2
	}
	c := &join.Client{Broker: broker}
	if caFile != "" {
		b, err := os.ReadFile(caFile) //nolint:gosec // the operator names the file
		if err != nil {
			printf(stderr, "dispatchyard node join: %v\n", err)
			return 2
		}
		c.Roots = x509.NewCertPool()
		if !c.Roots.AppendCertsFromPEM(b) {
			printf(stderr, "dispatchyard node join: --broker-ca %s holds no PEM certificate\n", caFile)
			return 2
		}
	}
	id, err := c.Join(ctx, code)
	if err != nil {
		printf(stderr, "dispatchyard node join: %v\n", err)
		return 1
	}
	if err := join.SaveIdentity(dir, id); err != nil {
		printf(stderr, "dispatchyard node join: %v\n", err)
		return 1
	}
	printf(stdout, "joined as %s\nidentity: %s (mode 0600)\nexpires:  %s; the node agent renews it\n",
		id.SPIFFEID, filepath.Join(dir, join.IdentityFile), id.Cert.NotAfter.UTC().Format("2006-01-02 15:04 UTC"))
	return 0
}
