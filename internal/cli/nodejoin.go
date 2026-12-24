package cli

import (
	"context"
	"errors"
	"flag"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/join"
)

const nodeJoinUsage = `usage: dispatchyard node join --broker https://HOST:PORT
                              (--code CODE | --code-file FILE | --token-file FILE)
                              [--dir DIR] [--once]

Join this machine to a customer with the one-time code an admin made on
the board's Join a machine page. It makes a key of its own, trades the
code and the key's request for a certificate that names the machine, and
saves both in DIR, for its owner only. The node agent renews the
certificate by itself from then on. HOST:PORT is the broker's machines'
address, its machine_listen setting. --code-file reads the code from a
file, such as a Secret's on Kubernetes, so it is in no command line, and
--once does nothing when DIR already holds an identity, so the join can
run each time a node agent's pod starts.

On a Kubernetes cluster the brokers list in their machine_clusters_file,
--token-file joins with no code: the file holds the service account token
the cluster issued for the node agent's pod, which names the node. With
--once it then also replaces an identity that expired.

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
	codeFile := fs.String("code-file", "", "a `file` holding the one-time join code, in place of --code")
	tokenFile := fs.String("token-file", "", "a `file` holding the pod's service account token, issued for the brokers, "+
		"in place of a code")
	once := fs.Bool("once", false, "do nothing if --dir already holds a machine's identity")
	dir := fs.String("dir", defaultNodeDir, "the `folder` the machine's identity is kept in")
	caFile := fs.String("broker-ca", "", "a PEM `file` of the CA that issued the broker's TLS certificate; "+
		"empty trusts the system's")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return 2
	}
	u, err := brokerURL(*broker)
	switch {
	case fs.NArg() > 0:
		printf(stderr, "dispatchyard node join: unexpected argument %q\n\n", fs.Arg(0))
	case err != nil:
		printf(stderr, "dispatchyard node join: %v\n\n", err)
	case given(*code, *codeFile, *tokenFile) > 1:
		printf(stderr, "dispatchyard node join: give one of --code, --code-file and --token-file\n\n")
	case given(*code, *codeFile, *tokenFile) == 0:
		printf(stderr, "dispatchyard node join: give the join code with --code or --code-file, "+
			"or a node's token with --token-file\n\n")
	default:
		replace := false
		if _, err := os.Stat(filepath.Join(*dir, join.IdentityFile)); *once && err == nil {
			id, err := join.LoadIdentity(*dir)
			switch {
			case err != nil:
				printf(stderr, "dispatchyard node join: %v\n", err)
				return 1
			case !time.Now().Before(id.Cert.NotAfter) && *tokenFile != "":
				printf(stdout, "%s holds an identity that expired at %s: joining again\n",
					*dir, id.Cert.NotAfter.UTC().Format(time.RFC3339))
				replace = true
			case !time.Now().Before(id.Cert.NotAfter):
				printf(stderr, "dispatchyard node join: %s holds an identity that expired at %s, which the node agent "+
					"cannot renew: remove it and join with a new code\n", *dir, id.Cert.NotAfter.UTC().Format(time.RFC3339))
				return 1
			default:
				printf(stdout, "%s already holds a machine's identity: nothing to do\n", *dir)
				return 0
			}
		}
		trade := (*join.Client).Join
		if *tokenFile != "" {
			trade = (*join.Client).JoinNode
		}
		for _, f := range []struct{ name, path string }{{"--code-file", *codeFile}, {"--token-file", *tokenFile}} {
			if f.path == "" {
				continue
			}
			b, err := os.ReadFile(f.path)
			if err != nil {
				printf(stderr, "dispatchyard node join: read %s: %v\n", f.name, err)
				return 2
			}
			*code = strings.TrimSpace(string(b))
		}
		return nodeJoin(ctx, &join.Client{Broker: u}, trade, *code, *dir, *caFile, replace, stdout, stderr)
	}
	fs.Usage()
	return 2
}

// given counts the values that are not empty.
func given(values ...string) int {
	n := 0
	for _, v := range values {
		if v != "" {
			n++
		}
	}
	return n
}

// nodeJoin trades credential, a code or a node's token, for an identity
// with trade, and saves it in dir, over one there only when replace is set.
func nodeJoin(ctx context.Context, c *join.Client, trade func(*join.Client, context.Context, string) (*join.Identity, error),
	credential, dir, caFile string, replace bool, stdout, stderr io.Writer,
) int {
	if _, err := os.Stat(filepath.Join(dir, join.IdentityFile)); !replace && !errors.Is(err, fs.ErrNotExist) {
		printf(stderr, "dispatchyard node join: %s already holds a machine's identity; "+
			"remove it first to join again\n", dir)
		return 2
	}
	roots, err := loadRoots(caFile)
	if err != nil {
		printf(stderr, "dispatchyard node join: %v\n", err)
		return 2
	}
	c.Roots = roots
	id, err := trade(c, ctx, credential)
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
