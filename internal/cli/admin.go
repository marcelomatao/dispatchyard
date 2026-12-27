package cli

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"strings"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
)

// socketEnv names the environment variable that holds the path of a local
// broker's admin socket, for when --socket is not given.
const socketEnv = "DISPATCHYARD_SOCKET"

// localCustomer is the customer of a local-mode broker whose owner named no
// other.
const localCustomer = "local"

// maxPages bounds how many pages a list reads.
const maxPages = 1000

// connFlags are the flags of a command that calls the broker.
type connFlags struct {
	socket, broker, customer string
	json                     bool
}

// addConnFlags adds the flags that say which broker to call, and how to
// print, to fs; and --customer when withCustomer is set.
func addConnFlags(fs *flag.FlagSet, withCustomer bool) *connFlags {
	c := new(connFlags)
	fs.StringVar(&c.socket, "socket", "",
		"`path` of a local broker's admin socket (default $"+socketEnv+", then the one that dispatchyard up runs from $"+homeEnv+
			", then, if you never signed in to a cluster's broker, the one it runs from ~/.dispatchyard)")
	fs.StringVar(&c.broker, "broker", "",
		"a cluster broker's https `URL`, called with the sign-in of dispatchyard login "+
			"(default, when neither variable of --socket is set: the broker login was given)")
	fs.BoolVar(&c.json, "json", false, "print the admin API's JSON instead of text")
	if withCustomer {
		fs.StringVar(&c.customer, "customer", "",
			"the customer `id` (default: the install's own over a local socket)")
	}
	return c
}

// dial connects to the broker the flags name, or else the first of: the
// socket $DISPATCHYARD_SOCKET names, the broker of the folder
// $DISPATCHYARD_HOME names, the one dispatchyard login was given, and the
// one that dispatchyard up runs from its usual folder.
func (c *connFlags) dial(ctx context.Context) (*adminConn, error) {
	switch {
	case c.socket != "" && c.broker != "":
		return nil, usageErrorf("give --socket or --broker, not both")
	case c.broker != "":
		if err := checkHTTPS("--broker", c.broker, true); err != nil {
			return nil, usageError{err}
		}
	}
	opts := dialOptions{socket: c.socket, broker: c.broker, now: time.Now}
	if opts.socket == "" && opts.broker == "" {
		opts.socket = os.Getenv(socketEnv)
		if dir := os.Getenv(homeEnv); opts.socket == "" && dir != "" {
			path, ok := upSocket(home.adminSocket)
			if !ok {
				return nil, fmt.Errorf("no broker runs from %s, which $%s names: start it with dispatchyard up, or unset the variable", dir, homeEnv)
			}
			opts.socket = path
		}
	}
	if opts.socket == "" {
		var err error
		if opts.tokenPath, err = tokenPath(); err != nil {
			return nil, err
		}
		if _, err := os.Stat(opts.tokenPath); opts.broker == "" && errors.Is(err, os.ErrNotExist) {
			if path, ok := upSocket(home.adminSocket); ok {
				opts.socket = path
			}
		}
	}
	return dialAdmin(ctx, opts)
}

// customerFor returns the customer the flags name, or, over a local socket,
// the install's own, which its broker lists first. A broker of an older
// build has only localCustomer and does not list it to its owner.
func (c *connFlags) customerFor(ctx context.Context, conn *adminConn) (string, error) {
	switch {
	case c.customer != "":
		return c.customer, nil
	case conn.local:
		resp, err := conn.client.ListCustomers(ctx, &adminv1.ListCustomersRequest{PageSize: 1})
		if code := status.Code(err); code == codes.PermissionDenied || code == codes.Unimplemented {
			return localCustomer, nil
		}
		if err != nil {
			return "", conn.describe(err)
		}
		if len(resp.GetCustomers()) == 0 {
			return localCustomer, nil
		}
		return resp.GetCustomers()[0].GetId(), nil
	}
	return "", usageErrorf("name the customer with --customer")
}

// dialOptions say how dialAdmin connects.
type dialOptions struct {
	// socket is a local broker's admin socket; when it is empty, the call
	// goes over https to broker, or else to the broker the token at
	// tokenPath was kept with, with that token.
	socket, broker, tokenPath string
	// roots are the certificates trusted for the broker; nil means the
	// system's.
	roots *x509.CertPool
	now   func() time.Time
}

// adminConn is a connection to a broker's admin API.
type adminConn struct {
	client adminv1.AdminServiceClient
	conn   *grpc.ClientConn
	// local is set over a local broker's socket, where the caller is its
	// owner and needs no sign-in.
	local bool
}

// dialAdmin connects to a broker's admin API as opts say: over a local
// broker's socket, as its owner, or over TLS 1.3 with the stored sign-in's
// ID token as the bearer token of every call. An expired sign-in is not
// sent.
func dialAdmin(ctx context.Context, opts dialOptions) (*adminConn, error) {
	if opts.socket != "" {
		if _, err := os.Stat(opts.socket); err != nil {
			return nil, fmt.Errorf("the broker's socket: %w", err)
		}
		conn, err := grpc.NewClient("unix:"+opts.socket, grpc.WithTransportCredentials(insecure.NewCredentials()))
		if err != nil {
			return nil, fmt.Errorf("the broker's socket: %w", err)
		}
		return &adminConn{client: adminv1.NewAdminServiceClient(conn), conn: conn, local: true}, nil
	}
	tok, err := loadToken(opts.tokenPath)
	switch {
	case errors.Is(err, errNotSignedIn) && opts.broker == "":
		return nil, fmt.Errorf("no broker to call: start one with dispatchyard up, or give --socket, or set $%s, for another local broker; "+
			"for a cluster's, sign in with dispatchyard login --broker URL", socketEnv)
	case err != nil:
		return nil, err
	case !opts.now().Before(tok.Expiry):
		return nil, fmt.Errorf("your sign-in expired at %s: run dispatchyard login",
			tok.Expiry.Local().Format(time.DateTime))
	}
	broker := opts.broker
	if broker == "" {
		broker = tok.Broker
	}
	if broker == "" {
		return nil, usageErrorf("name the broker with --broker, or sign in with dispatchyard login --broker URL")
	}
	target, err := brokerTarget(broker)
	if err != nil {
		return nil, err
	}
	creds := credentials.NewTLS(&tls.Config{MinVersion: tls.VersionTLS13, RootCAs: opts.roots})
	conn, err := grpc.NewClient(target, grpc.WithTransportCredentials(creds),
		grpc.WithPerRPCCredentials(idTokenCreds(tok.IDToken)))
	if err != nil {
		return nil, fmt.Errorf("the broker: %w", err)
	}
	return &adminConn{client: adminv1.NewAdminServiceClient(conn), conn: conn}, nil
}

// brokerTarget returns the host:port of a broker's https URL.
func brokerTarget(raw string) (string, error) {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" {
		return "", fmt.Errorf("the broker's address %q is not an https URL", raw)
	}
	port := u.Port()
	if port == "" {
		port = "443"
	}
	return net.JoinHostPort(u.Hostname(), port), nil
}

// close closes the connection; nothing is lost when that fails.
func (c *adminConn) close() { _ = c.conn.Close() }

// describe returns what a person reads for a failed call: the broker's
// message, cleaned, since it may quote what an agent wrote, with what to
// do about it.
func (c *adminConn) describe(err error) error {
	s, ok := status.FromError(err)
	if !ok {
		return errors.New(cleanLine(err.Error()))
	}
	msg := cleanLine(s.Message())
	switch s.Code() {
	case codes.Unauthenticated:
		if c.local {
			return fmt.Errorf("the broker did not take the call: %s", msg)
		}
		return fmt.Errorf("the broker did not take your sign-in: %s; run dispatchyard login", msg)
	case codes.PermissionDenied:
		return fmt.Errorf("the broker refused: %s", msg)
	case codes.Unavailable:
		return fmt.Errorf("the broker is not reachable: %s", msg)
	case codes.DeadlineExceeded:
		return errors.New("the broker did not answer in time")
	}
	return errors.New(msg)
}

// idTokenCreds sends an ID token as each call's bearer token, over TLS only.
type idTokenCreds string

func (b idTokenCreds) GetRequestMetadata(context.Context, ...string) (map[string]string, error) {
	return map[string]string{"authorization": "Bearer " + string(b)}, nil
}

func (idTokenCreds) RequireTransportSecurity() bool { return true }

// allPages calls fetch with each page token in turn, from the first page
// to the last.
func allPages(fetch func(token string) (next string, err error)) error {
	token := ""
	for range maxPages {
		next, err := fetch(token)
		if err != nil || next == "" {
			return err
		}
		token = next
	}
	return fmt.Errorf("the list is over %d pages", maxPages)
}

// call is a command that calls the broker's admin API.
type call struct {
	name, summary string
	// args are the names of its arguments, which it takes all of.
	args []string
	// flags adds the command's flags to fs and returns its function.
	flags func(fs *flag.FlagSet) callFunc
}

// callFunc runs a call with its arguments; a usageError is a usage error.
type callFunc func(ctx context.Context, args []string, stdout io.Writer) error

// usageError is an error in how a command was called.
type usageError struct{ err error }

func (e usageError) Error() string { return e.err.Error() }
func (e usageError) Unwrap() error { return e.err }

func usageErrorf(format string, a ...any) error { return usageError{fmt.Errorf(format, a...)} }

// runGroup runs the command of group args name, such as "agents list".
func runGroup(ctx context.Context, group string, calls []call, args []string, stdout, stderr io.Writer) int {
	usage := func() {
		printf(stderr, "usage: dispatchyard %s <command> [flags]\n\nCommands:\n", group)
		for _, c := range calls {
			printf(stderr, "  %-8s %s\n", strings.TrimPrefix(c.name, group+" "), c.summary)
		}
	}
	name, rest, ok := cutCommand(args)
	if !ok {
		usage()
		return 2
	}
	switch {
	case name == "help" || name == "--help" || name == "-help" || name == "-h":
		usage()
		return 0
	case strings.HasPrefix(name, "-"):
		usage()
		return 2
	}
	for _, c := range calls {
		if c.name == group+" "+name {
			return runCall(ctx, c, rest, stdout, stderr)
		}
	}
	printf(stderr, "dispatchyard: unknown command \"%s %s\"\n\n", group, name)
	usage()
	return 2
}

// runCall parses a call's flags, which may come before or after its
// arguments, and runs it within its timeout.
func runCall(ctx context.Context, c call, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("dispatchyard "+c.name, flag.ContinueOnError)
	fs.SetOutput(stderr)
	fs.Usage = func() {
		printf(stderr, "usage: dispatchyard %s [flags] %s\n\n%s.\n\nFlags:\n", c.name, strings.Join(c.args, " "), c.summary)
		fs.PrintDefaults()
	}
	timeout := fs.Duration("timeout", time.Minute, "how long to wait for the broker")
	run := c.flags(fs)
	var pos []string
	for {
		if err := fs.Parse(args); err != nil {
			if errors.Is(err, flag.ErrHelp) {
				return 0
			}
			return 2
		}
		if fs.NArg() == 0 {
			break
		}
		pos, args = append(pos, fs.Arg(0)), fs.Args()[1:]
	}
	if len(pos) != len(c.args) {
		if len(pos) > len(c.args) {
			printf(stderr, "dispatchyard %s: unexpected argument %q\n\n", c.name, pos[len(c.args)])
		} else {
			printf(stderr, "dispatchyard %s: name the %s\n\n", c.name, c.args[len(pos)])
		}
		fs.Usage()
		return 2
	}
	ctx, cancel := context.WithTimeout(ctx, *timeout)
	defer cancel()
	err := run(ctx, pos, stdout)
	var usage usageError
	switch {
	case errors.As(err, &usage):
		printf(stderr, "dispatchyard %s: %s\n\n", c.name, cleanLine(err.Error()))
		fs.Usage()
		return 2
	case err != nil:
		// What failed may quote the broker, the provider or an agent.
		printf(stderr, "dispatchyard %s: %s\n", c.name, cleanLine(err.Error()))
		return 1
	}
	return 0
}

// cutCommand splits args into the command's name and its own arguments,
// and says whether there was a name.
func cutCommand(args []string) (name string, rest []string, ok bool) {
	if len(args) == 0 {
		return "", nil, false
	}
	return args[0], args[1:], true
}
