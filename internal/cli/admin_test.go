package cli

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
)

// fakeAdmin is an admin API that answers from what a test puts in it and
// records what it was asked.
type fakeAdmin struct {
	local   string // the install's own customer, listed without a record of the call
	listErr error  // ListCustomers' answer, when set, without a record either
	adminv1.UnimplementedAdminServiceServer

	mu sync.Mutex
	// auth are the authorization values of the calls.
	auth []string
	// customers are the customer ids of the calls that name one.
	customers []string
	agents    []*adminv1.Agent
	// blockers are listed in their order, by their clear fields only, and
	// returned whole by GetBlocker.
	blockers []*adminv1.Blocker
	// listed are the ListBlockers requests, and answered the
	// AnswerBlocker requests, which answerErr, when set, refuses.
	listed    []*adminv1.ListBlockersRequest
	answered  []*adminv1.AnswerBlockerRequest
	answerErr error
	overruled []*adminv1.OverruleAnswerRequest
	// customerList are the customers, CreateCustomer adds to.
	customerList []*adminv1.Customer
	// rules and learned are listed, and proposed, decisions and rolledBack
	// are what was asked for.
	rules      []*adminv1.Rule
	learned    []*adminv1.LearnedValue
	proposed   []*adminv1.RuleText
	decisions  []string
	rolledBack *adminv1.RollBackLearnedValueRequest
	// err, when set, is every call's answer.
	err error
}

func (f *fakeAdmin) CreateCustomer(ctx context.Context, req *adminv1.CreateCustomerRequest) (*adminv1.Customer, error) {
	if err := f.record(ctx, req.GetCustomerId()); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, c := range f.customerList {
		if c.GetId() == req.GetCustomerId() {
			return nil, status.Error(codes.AlreadyExists, "the customer exists already")
		}
	}
	c := &adminv1.Customer{Id: req.GetCustomerId(), CreateTime: timestamppb.New(raisedAt), CreatedBy: "adam@example.test"}
	f.customerList = append(f.customerList, c)
	return c, nil
}

func (f *fakeAdmin) ListCustomers(ctx context.Context, req *adminv1.ListCustomersRequest) (*adminv1.ListCustomersResponse, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	if f.local != "" {
		return &adminv1.ListCustomersResponse{Customers: []*adminv1.Customer{{Id: f.local}}}, nil
	}
	if err := f.record(ctx, ""); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return onePage(f.customerList, req.GetPageToken(), func(page []*adminv1.Customer, next string) *adminv1.ListCustomersResponse {
		return &adminv1.ListCustomersResponse{Customers: page, NextPageToken: next}
	})
}

func (f *fakeAdmin) ListBlockers(ctx context.Context, req *adminv1.ListBlockersRequest) (*adminv1.ListBlockersResponse, error) {
	if err := f.record(ctx, req.GetCustomerId()); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listed = append(f.listed, req)
	var bare []*adminv1.Blocker
	for _, b := range f.blockers {
		bare = append(bare, &adminv1.Blocker{
			Id: b.GetId(), Agent: b.GetAgent(), SessionId: b.GetSessionId(), Level: b.GetLevel(),
			State: b.GetState(), RaiseTime: b.GetRaiseTime(), DeadlineTime: b.GetDeadlineTime(),
		})
	}
	return onePage(bare, req.GetPageToken(), func(page []*adminv1.Blocker, next string) *adminv1.ListBlockersResponse {
		return &adminv1.ListBlockersResponse{Blockers: page, NextPageToken: next}
	})
}

func (f *fakeAdmin) AnswerBlocker(ctx context.Context, req *adminv1.AnswerBlockerRequest) (*adminv1.Answer, error) {
	if err := f.record(ctx, req.GetCustomerId()); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answered = append(f.answered, req)
	if f.answerErr != nil {
		return nil, f.answerErr
	}
	return &adminv1.Answer{
		BlockerId: req.GetBlockerId(), Level: adminv1.Level_LEVEL_D, Option: req.GetOption(), Text: req.GetText(),
		Reason: req.GetReason(), AnsweredBy: "uid=1000", AnswererKind: "person", SignInMethod: "local-socket",
		KeyId: "key-1", Signature: "sig",
	}, nil
}

func (f *fakeAdmin) OverruleAnswer(ctx context.Context, req *adminv1.OverruleAnswerRequest) (*adminv1.Answer, error) {
	if err := f.record(ctx, req.GetCustomerId()); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.overruled = append(f.overruled, req)
	return &adminv1.Answer{BlockerId: req.GetBlockerId(), Option: req.GetOption(), Text: req.GetText(), Reason: req.GetReason()}, nil
}

func (f *fakeAdmin) GetBlocker(ctx context.Context, req *adminv1.GetBlockerRequest) (*adminv1.Blocker, error) {
	if err := f.record(ctx, req.GetCustomerId()); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, b := range f.blockers {
		if b.GetId() == req.GetBlockerId() {
			return b, nil
		}
	}
	return nil, status.Error(codes.NotFound, "no such blocker")
}

func (f *fakeAdmin) record(ctx context.Context, customer string) error {
	md, _ := metadata.FromIncomingContext(ctx)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.auth = append(f.auth, strings.Join(md.Get("authorization"), ","))
	f.customers = append(f.customers, customer)
	return f.err
}

// ListAgents answers one agent a page, so the command line has to page.
func (f *fakeAdmin) ListAgents(ctx context.Context, req *adminv1.ListAgentsRequest) (*adminv1.ListAgentsResponse, error) {
	if err := f.record(ctx, req.GetCustomerId()); err != nil {
		return nil, err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return onePage(f.agents, req.GetPageToken(), func(page []*adminv1.Agent, next string) *adminv1.ListAgentsResponse {
		return &adminv1.ListAgentsResponse{Agents: page, NextPageToken: next}
	})
}

// onePage returns the item at the index token names, and the next token.
func onePage[T any, R any](items []T, token string, build func([]T, string) R) (R, error) {
	i := 0
	if token != "" {
		i = int(token[0] - '0')
	}
	var zero R
	if i > len(items) {
		return zero, status.Error(codes.InvalidArgument, "bad page token")
	}
	page := items[i:min(i+1, len(items))]
	next := ""
	if i+1 < len(items) {
		next = string(rune('0' + i + 1))
	}
	return build(page, next), nil
}

// shortDir returns a new short folder for a socket, whose path is limited
// to about a hundred bytes, which the test's own temp dir may pass.
func shortDir(t *testing.T) string {
	t.Helper()
	dir, err := os.MkdirTemp("", "dy")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return dir
}

// serveSocket serves f on a Unix socket until the test ends, and returns
// the socket's path.
func serveSocket(t *testing.T, f *fakeAdmin) string {
	t.Helper()
	path := filepath.Join(shortDir(t), "admin.sock")
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "unix", path)
	if err != nil {
		t.Fatal(err)
	}
	serve(t, grpc.NewServer(), f, ln)
	return path
}

// serveTLS serves f over TLS 1.3 on loopback until the test ends, with a
// certificate for 127.0.0.1, and returns its https address and the pool
// that trusts it.
func serveTLS(t *testing.T, f *fakeAdmin) (string, *x509.CertPool) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "broker"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool := x509.NewCertPool()
	pool.AddCert(cert)
	creds := credentials.NewTLS(&tls.Config{
		MinVersion: tls.VersionTLS13, Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}},
	})
	var lc net.ListenConfig
	ln, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	serve(t, grpc.NewServer(grpc.Creds(creds)), f, ln)
	return "https://" + ln.Addr().String(), pool
}

func serve(t *testing.T, srv *grpc.Server, f *fakeAdmin, ln net.Listener) {
	t.Helper()
	adminv1.RegisterAdminServiceServer(srv, f)
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = srv.Serve(ln)
	}()
	t.Cleanup(func() {
		srv.Stop()
		<-served
	})
}

// Over the local socket a call needs no sign-in, and names the local
// install's own customer, as its broker lists it, unless --customer names another. Lists are read to
// their last page.
func TestAgentsListOverSocket(t *testing.T) {
	f := &fakeAdmin{agents: []*adminv1.Agent{
		{Name: "build-bot", Owner: "ops", LiveSessions: 2, StaleSessions: 1},
		{Name: "\x1b[31mrogue\x1b[0m", Owner: "eve", LiveSessions: 0},
	}, local: "shop"}
	sock := serveSocket(t, f)
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())

	code, out, errOut := runCLI(t, "agents", "list", "--socket", sock)
	if code != 0 {
		t.Fatalf("exit %d: %s", code, errOut)
	}
	want := "NAME       OWNER  LIVE  STALE\n" +
		"build-bot  ops    2     1\n" +
		"rogue      eve    0     0\n"
	if out != want {
		t.Errorf("agents list printed\n%q\nwant\n%q", out, want)
	}
	if strings.Join(f.customers, ",") != "shop,shop" || strings.Join(f.auth, "") != "" {
		t.Errorf("the calls named customers %q with authorization %q", f.customers, f.auth)
	}

	// DISPATCHYARD_SOCKET names the socket too, and flags may follow the
	// command's arguments.
	t.Setenv("DISPATCHYARD_SOCKET", sock)
	code, out, errOut = runCLI(t, "agents", "list", "--json", "--customer", "acme")
	if code != 0 || !strings.Contains(out, `"name": "build-bot"`) || !strings.Contains(out, `"liveSessions": 2`) {
		t.Errorf("agents list --json: exit %d, %q, %s", code, out, errOut)
	}
	if got := f.customers[len(f.customers)-1]; got != "acme" {
		t.Errorf("the last call named customer %q, want acme", got)
	}
}

// A local broker of an older build, which does not list its customers to its
// owner, is asked for the one customer it has.
func TestAnOlderLocalBroker(t *testing.T) {
	for _, code := range []codes.Code{codes.PermissionDenied, codes.Unimplemented} {
		f := &fakeAdmin{listErr: status.Error(code, "no")}
		if exit, _, errOut := runCLI(t, "agents", "list", "--socket", serveSocket(t, f)); exit != 0 || strings.Join(f.customers, ",") != "local" {
			t.Errorf("%s: exit %d, customers %q: %s", code, exit, f.customers, errOut)
		}
	}
	f := &fakeAdmin{listErr: status.Error(codes.Internal, "broken")}
	if exit, _, errOut := runCLI(t, "agents", "list", "--socket", serveSocket(t, f)); exit != 1 || !strings.Contains(errOut, "broken") {
		t.Errorf("another error: exit %d, %s", exit, errOut)
	}
}

// The broker's refusal is printed cleaned, with exit status 1.
func TestAgentsListRefused(t *testing.T) {
	f := &fakeAdmin{err: status.Error(codes.PermissionDenied, "you may not\x1b]0;x\x07 read")}
	sock := serveSocket(t, f)
	code, out, errOut := runCLI(t, "agents", "list", "--socket", sock)
	if code != 1 || out != "" {
		t.Errorf("exit %d, stdout %q; want 1 and nothing", code, out)
	}
	if !strings.Contains(errOut, "the broker refused: you may not read") {
		t.Errorf("stderr %q, want the refusal, cleaned", errOut)
	}
}

func TestAdminUsageErrors(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", t.TempDir())
	t.Setenv("DISPATCHYARD_SOCKET", "")
	tests := []struct {
		name string
		args []string
		want string
	}{
		{name: "no subcommand", args: []string{"agents"}, want: "usage: dispatchyard agents"},
		{name: "unknown subcommand", args: []string{"agents", "kill"}, want: `unknown command "agents kill"`},
		{name: "an argument too many", args: []string{"agents", "list", "x"}, want: "unexpected argument"},
		{name: "socket and broker", args: []string{"agents", "list", "--socket", "s", "--broker", "https://b"}, want: "not both"},
		{name: "plain http broker", args: []string{"agents", "list", "--broker", "http://b"}, want: "https"},
		{name: "no broker or socket", args: []string{"agents", "list", "--customer", "acme"}, want: "dispatchyard login"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, _, errOut := runCLI(t, tt.args...)
			if code == 0 || !strings.Contains(errOut, tt.want) {
				t.Errorf("exit %d, stderr %q; want a failure naming %q", code, errOut, tt.want)
			}
		})
	}
}

// A call goes to the broker a flag names, else to the environment's, else
// to the one signed in to, else to the one in the usual folder.
func TestDialPicksTheBroker(t *testing.T) {
	user, other := t.TempDir(), t.TempDir()
	t.Setenv("HOME", user)
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(user, ".config"))
	usual, named := home(filepath.Join(user, ".dispatchyard")).adminSocket(), home(other).adminSocket()
	for _, path := range []string{usual, named} { // that a file is there is all dial looks at
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		name                       string
		flags                      connFlags
		envSocket, envHome, signIn string
		want                       string // the target, or what the error says
	}{
		{name: "nothing named", want: "unix:" + usual},
		{name: "signed in", signIn: "https://dy.example.test", want: "dy.example.test:443"},
		{name: "a folder, and signed in", envHome: other, signIn: "https://dy.example.test", want: "unix:" + named},
		{name: "a folder and a socket", envHome: other, envSocket: usual, signIn: "https://dy.example.test", want: "unix:" + usual},
		{name: "a socket's flag", flags: connFlags{socket: usual}, envHome: other, envSocket: named, want: "unix:" + usual},
		{
			name: "a broker's flag", flags: connFlags{broker: "https://two.example.test"}, envHome: other, envSocket: named,
			signIn: "https://dy.example.test", want: "two.example.test:443",
		},
		{name: "a folder with no broker", envHome: user, signIn: "https://dy.example.test", want: "no broker runs from " + user},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv(socketEnv, tc.envSocket)
			t.Setenv(homeEnv, tc.envHome)
			path, err := tokenPath()
			if err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(path); err != nil {
				t.Fatal(err)
			}
			if tc.signIn != "" {
				tok := testToken()
				tok.Broker, tok.Expiry = tc.signIn, time.Now().Add(time.Hour)
				if err := saveToken(path, tok); err != nil {
					t.Fatal(err)
				}
			}
			var got string
			conn, err := tc.flags.dial(t.Context())
			if err != nil {
				got = err.Error()
			} else {
				got = conn.conn.Target()
				conn.close()
			}
			if got != tc.want && (err == nil || !strings.Contains(got, tc.want)) {
				t.Errorf("dial() goes to %q, want %q", got, tc.want)
			}
		})
	}
}

// Over https a call carries the stored ID token as its bearer token, over
// TLS 1.3 to the broker login named or --broker names.
func TestDialBrokerSendsTheToken(t *testing.T) {
	f := &fakeAdmin{}
	addr, pool := serveTLS(t, f)
	tok := testToken()
	tok.Broker, tok.Expiry = addr, time.Now().Add(time.Hour)
	path := filepath.Join(t.TempDir(), "token.json")
	if err := saveToken(path, tok); err != nil {
		t.Fatal(err)
	}
	conn, err := dialAdmin(t.Context(), dialOptions{tokenPath: path, roots: pool, now: time.Now})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.close()
	if conn.local {
		t.Error("an https connection says it is local")
	}
	if _, err := conn.client.ListAgents(t.Context(), &adminv1.ListAgentsRequest{CustomerId: "acme"}); err != nil {
		t.Fatal(err)
	}
	if len(f.auth) != 1 || f.auth[0] != "Bearer "+tok.IDToken {
		t.Errorf("the call's authorization = %q, want the stored token", f.auth)
	}
}

// An expired sign-in is not sent: the person is told to sign in again.
func TestDialBrokerRefusesAnExpiredToken(t *testing.T) {
	tok := testToken()
	tok.Expiry = time.Now().Add(-time.Minute)
	path := filepath.Join(t.TempDir(), "token.json")
	if err := saveToken(path, tok); err != nil {
		t.Fatal(err)
	}
	_, err := dialAdmin(t.Context(), dialOptions{tokenPath: path, now: time.Now})
	if err == nil || !strings.Contains(err.Error(), "expired") || !strings.Contains(err.Error(), "dispatchyard login") {
		t.Errorf("dialAdmin() = %v, want an expired sign-in", err)
	}
}
