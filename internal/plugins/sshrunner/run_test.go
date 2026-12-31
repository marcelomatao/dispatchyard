package sshrunner

import (
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"
	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/runner"
	"github.com/marcelomatao/dispatchyard/internal/stepsign"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin/contract"
)

// runnerWorld is a runner served on a socket, configured to reach a test
// sshd as the machine builder-1, its scopes stood in for by fake.
type runnerWorld struct {
	conn   *grpc.ClientConn
	client runnerv1.RunnerClient
	fake   *fakeScopes
	sshd   *testSSHD
	// marks is where the runner keeps signatures' marks.
	marks string
}

func newRunnerWorld(t *testing.T) *runnerWorld {
	t.Helper()
	return newRunnerWorldWith(t, stepsign.Unsigned)
}

// newRunnerWorldWith is newRunnerWorld with the step_keys grant keys, on a
// machine that keeps marks in the folder given, if any.
func newRunnerWorldWith(t *testing.T, keys string, marks ...string) *runnerWorld {
	t.Helper()
	signer, key := testKey(t)
	d := startSSHD(t, signer.PublicKey())
	dir, err := os.MkdirTemp("", "dys") // short, for a unix socket's path
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	fake := &fakeScopes{}
	r := &Runner{knownHosts: filepath.Join(dir, "known_hosts"), setupTimeout: defaultSetupTimeout,
		giveUpAfter: 500 * time.Millisecond,
		scopes:      func(context.Context, *ssh.Client) (scopes, error) { return fake, nil }}
	r.steps.MinGrace, r.marks = time.Millisecond, filepath.Join(dir, "used")
	if len(marks) > 0 {
		r.marks = marks[0]
	}
	ctx, cancel := context.WithCancel(context.Background())
	served := make(chan error, 1)
	go func() { served <- runner.Serve(ctx, filepath.Join(dir, "s"), r) }()
	t.Cleanup(func() { cancel(); <-served })
	conn, err := grpc.NewClient("unix://"+filepath.Join(dir, "s"), grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	var grants []*pluginv1.Grant
	given := d.grants("builder-1", key)
	given["step_keys"] = keys
	for k, v := range given {
		grants = append(grants, &pluginv1.Grant{Need: k, Value: v})
	}
	ok := false
	for deadline := time.Now().Add(5 * time.Second); !ok && time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		_, err = pluginv1.NewPluginClient(conn).Configure(t.Context(), &pluginv1.ConfigureRequest{Grants: grants})
		ok = err == nil
	}
	if !ok {
		t.Fatalf("Configure: %v", err)
	}
	return &runnerWorld{conn: conn, client: runnerv1.NewRunnerClient(conn), fake: fake, sshd: d, marks: r.marks}
}

// ran is what a Run streamed.
type ran struct {
	unit           string
	stdout, stderr strings.Builder
	exited         *runnerv1.Exited
}

func (w *runnerWorld) run(ctx context.Context, lease string, argv ...string) (*ran, error) {
	s, err := w.client.Run(ctx, &runnerv1.RunRequest{LeaseId: lease, Machine: "builder-1", Argv: argv,
		Caps: &runnerv1.Caps{MemoryHighBytes: 64 << 20, CpuMillis: 500}})
	if err != nil {
		return nil, err
	}
	out := &ran{}
	for {
		e, err := s.Recv()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return out, err
		}
		switch e := e.GetEvent().(type) {
		case *runnerv1.RunEvent_Started:
			out.unit = e.Started.GetUnit()
		case *runnerv1.RunEvent_Output:
			if e.Output.GetStream() == runnerv1.Stream_STREAM_STDERR {
				out.stderr.Write(e.Output.GetData())
			} else {
				out.stdout.Write(e.Output.GetData())
			}
		case *runnerv1.RunEvent_Exited:
			out.exited = e.Exited
		}
	}
}

// A step is held at the runner's floor when the broker asks for less.
func TestRunHoldsAStepAtLeastAtItsFloor(t *testing.T) {
	w := newRunnerWorld(t)
	s, err := w.client.Run(t.Context(), &runnerv1.RunRequest{LeaseId: "lse_A1", Machine: "builder-1", Argv: []string{"true"},
		Caps: &runnerv1.Caps{MemoryHighBytes: 1, CpuMillis: 1}})
	for err == nil {
		_, err = s.Recv()
	}
	if c := w.fake.caps["dy-lse_A1.scope"]; !errors.Is(err, io.EOF) || c.GetMemoryHighBytes() != 64<<20 || c.GetCpuMillis() != 100 {
		t.Errorf("%v; the scope's caps: %v, want the floor", err, c)
	}
}

func TestRunRunsAStepInItsScopeAndStreamsIt(t *testing.T) {
	w := newRunnerWorld(t)
	got, err := w.run(t.Context(), "lse_A1", "sh", "-c", "echo out; echo err >&2; echo $0; exit 3")
	if err != nil {
		t.Fatal(err)
	}
	if got.unit != "dy-lse_A1.scope" || w.fake.pids["dy-lse_A1.scope"] == 0 {
		t.Errorf("started in %q, scopes %v", got.unit, w.fake.pids)
	}
	if c := w.fake.caps["dy-lse_A1.scope"]; c.GetMemoryHighBytes() != 64<<20 || c.GetCpuMillis() != 500 {
		t.Errorf("the scope's caps: %v", c)
	}
	if got.stdout.String() != "out\nsh\n" || got.stderr.String() != "err\n" {
		t.Errorf("streamed %q and %q", got.stdout.String(), got.stderr.String())
	}
	if e := got.exited; e.GetCode() != 3 || e.GetSignal() != "" || e.GetPeakMemoryBytes() != 42<<20 {
		t.Errorf("exited %v, want code 3 and the scope's peak", e)
	}
}

// A step whose scope cannot be made never runs, not even uncapped.
func TestRunNeverStartsAStepItCouldNotCap(t *testing.T) {
	w := newRunnerWorld(t)
	w.fake.refuse = errors.New("no manager")
	mark := filepath.Join(t.TempDir(), "ran")
	_, err := w.run(t.Context(), "lse_A1", "touch", mark)
	if status.Code(err) != codes.FailedPrecondition {
		t.Errorf("Run = %v, want FailedPrecondition", err)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(mark); err == nil {
		t.Error("the step ran though its scope was never made")
	}
}

func TestRunRefusesWhatItMayNotRun(t *testing.T) {
	w := newRunnerWorld(t)
	for _, r := range []*runnerv1.RunRequest{
		{Machine: "builder-9"},
		{Machine: "builder-2", Customer: "acme"},
		{Machine: "globex/builder-2", Customer: "acme"},
		{Machine: "builder-2"},
	} {
		r.LeaseId, r.Argv = "lse_A1", []string{"true"}
		s, err := w.client.Run(t.Context(), r)
		if err == nil {
			_, err = s.Recv()
		}
		if status.Code(err) != codes.NotFound {
			t.Errorf("machine %q for customer %q: %v, want NotFound", r.GetMachine(), r.GetCustomer(), err)
		}
	}
	if _, err := w.client.Stop(t.Context(), &runnerv1.StopRequest{LeaseId: "lse_A1"}); status.Code(err) != codes.NotFound {
		t.Errorf("Stop with no step: %v, want NotFound", err)
	}
}

// With step keys granted, a step runs only when one of its customer's keys
// signed it, and once for each signature.
func TestRunNeedsAnAgentsSignature(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	w := newRunnerWorldWith(t, "acme="+plugins.PublicKeyText(pub))
	contract.SignedOnly(t, w.conn, "acme", "builder-1", key)
	mark := filepath.Join(t.TempDir(), "ran")
	argv := []string{"sh", "-c", "echo x >> " + mark}
	sig := stepsign.Sign(key, stepsign.Step{Lease: "lse_A1", Machine: "builder-1", Argv: argv}, time.Now())
	signed := &runnerv1.StepSignature{SignedAtUnixNano: sig.At.UnixNano(), Ed25519: sig.Sig}
	for i, c := range []struct {
		name string
		argv []string
		sig  *runnerv1.StepSignature
		want codes.Code
	}{
		{"unsigned", argv, nil, codes.PermissionDenied},
		{"another command", []string{"touch", mark}, signed, codes.PermissionDenied},
		{"signed", argv, signed, codes.OK},
		{"the same signature again", argv, signed, codes.PermissionDenied},
	} {
		s, err := w.client.Run(t.Context(), &runnerv1.RunRequest{LeaseId: "lse_A1", Customer: "acme", Machine: "builder-1",
			Argv: c.argv, Signature: c.sig, Caps: &runnerv1.Caps{MemoryHighBytes: 64 << 20}})
		for err == nil {
			_, err = s.Recv()
		}
		if errors.Is(err, io.EOF) {
			err = nil
		}
		if status.Code(err) != c.want {
			t.Errorf("%s: %v, want %v", c.name, err, c.want)
		}
		if b, _ := os.ReadFile(mark); i < 2 && len(b) != 0 || i >= 2 && string(b) != "x\n" {
			t.Errorf("after %s, the step had written %q", c.name, b)
		}
	}
}

// Two brokers have a runner each: a step signed once runs through one of them,
// and marks are kept no longer than they matter.
func TestASignatureCountsOnceForEveryRunnerOfAMachine(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	first := newRunnerWorldWith(t, "acme="+plugins.PublicKeyText(pub))
	second := newRunnerWorldWith(t, "acme="+plugins.PublicKeyText(pub), first.marks)
	old := filepath.Join(first.marks, "0123")
	if err := os.MkdirAll(old, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chtimes(old, time.Now(), time.Now().Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	send := func(w *runnerWorld, s stepsign.Signature) error {
		run, err := w.client.Run(t.Context(), &runnerv1.RunRequest{LeaseId: "lse_A1", Customer: "acme", Machine: "builder-1",
			Argv: []string{"true"}, Signature: &runnerv1.StepSignature{SignedAtUnixNano: s.At.UnixNano(), Ed25519: s.Sig}})
		for err == nil {
			_, err = run.Recv()
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		return err
	}
	step := stepsign.Step{Lease: "lse_A1", Machine: "builder-1", Argv: []string{"true"}}
	s := stepsign.Sign(key, step, time.Now())
	if err := send(first, s); err != nil {
		t.Fatalf("the first runner: %v", err)
	}
	if err := send(second, s); status.Code(err) != codes.PermissionDenied {
		t.Errorf("the second runner: %v, want PermissionDenied", err)
	}
	if err := send(second, stepsign.Sign(key, step, time.Now())); err != nil {
		t.Errorf("the step signed again: %v", err)
	}
	if _, err := os.Stat(old); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("an old mark is kept: %v", err)
	}
	// Where no mark can be kept, no signed step runs.
	nowhere := newRunnerWorldWith(t, "acme="+plugins.PublicKeyText(pub), "/dev/null/used")
	if err := send(nowhere, stepsign.Sign(key, step, time.Now())); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("a machine that keeps no mark: %v, want FailedPrecondition", err)
	}
}

// A machine whose host key is not the granted one is never logged in to.
func TestDialRefusesAMachineWithAnotherHostKey(t *testing.T) {
	signer, key := testKey(t)
	granted := startSSHD(t, signer.PublicKey())
	impostor := startSSHD(t, signer.PublicKey())
	g := impostor.grants("builder-1", key)
	g["known_hosts"] = strings.Replace(granted.grants("builder-1", key)["known_hosts"],
		hostPort(granted.addr), hostPort(impostor.addr), 1)
	cfg, err := configure(g, filepath.Join(t.TempDir(), "known_hosts"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dial(t.Context(), cfg.machines["builder-1"], cfg); err == nil || !strings.Contains(err.Error(), "key mismatch") {
		t.Errorf("dial with another host key: %v, want a host key mismatch", err)
	}
	c, err := dial(t.Context(), cfg.machines["builder-1"], mustConfigure(t, impostor.grants("builder-1", key)))
	if err != nil {
		t.Fatalf("dial with its own host key: %v", err)
	}
	_ = c.Close()
}

func mustConfigure(t *testing.T, g map[string]string) *config {
	t.Helper()
	cfg, err := configure(g, filepath.Join(t.TempDir(), "known_hosts"))
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func hostPort(addr string) string {
	h, p, _ := strings.Cut(addr, ":")
	return "[" + h + "]:" + p
}

func TestStopEndsAStepAndKillsOneThatWillNotEnd(t *testing.T) {
	w := newRunnerWorld(t)
	type result struct {
		ran *ran
		err error
	}
	start := func(lease string, argv ...string) chan result {
		c := make(chan result, 1)
		go func() { r, err := w.run(t.Context(), lease, argv...); c <- result{r, err} }()
		return c
	}
	// Each step marks a file once it runs, past its gate.
	dir := t.TempDir()
	polite := start("lse_P", "sh", "-c", `touch "$1"; exec sleep 60`, "sh", filepath.Join(dir, "P"))
	stubborn := start("lse_S", "sh", "-c", `trap "" TERM; touch "$1"; sleep 60`, "sh", filepath.Join(dir, "S"))
	waitFor(t, func() bool { return exists(filepath.Join(dir, "P")) && exists(filepath.Join(dir, "S")) })
	if _, err := w.run(t.Context(), "lse_P", "true"); status.Code(err) != codes.AlreadyExists {
		t.Errorf("a second step under a running lease: %v, want AlreadyExists", err)
	}
	for _, lease := range []string{"lse_P", "lse_S"} {
		if _, err := w.client.Stop(t.Context(), &runnerv1.StopRequest{LeaseId: lease, Grace: durationpb.New(300 * time.Millisecond)}); err != nil {
			t.Fatalf("Stop %s: %v", lease, err)
		}
	}
	for lease, c := range map[string]chan result{"lse_P": polite, "lse_S": stubborn} {
		select {
		case r := <-c:
			want := map[string]string{"lse_P": "TERM", "lse_S": "KILL"}[lease]
			if r.err != nil || r.ran.exited.GetSignal() != want || r.ran.exited.GetCode() != -1 {
				t.Errorf("%s: %v, %v; want ended by %s", lease, r.err, r.ran.exited, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("%s still runs after Stop", lease)
		}
	}
}

// A step whose session does not end once it is killed, as when the
// machine's manager does not answer, ends the run after the wait: the
// runner does not hold the lease for ever.
func TestRunGivesUpOnAStepThatDoesNotEnd(t *testing.T) {
	w := newRunnerWorld(t)
	w.fake.deaf = true
	done := make(chan error, 1)
	ran := filepath.Join(t.TempDir(), "ran")
	go func() {
		_, err := w.run(t.Context(), "lse_D", "sh", "-c", `touch "$1"; exec sleep 3`, "sh", ran)
		done <- err
	}()
	waitFor(t, func() bool { return exists(ran) })
	if _, err := w.client.Stop(t.Context(), &runnerv1.StopRequest{LeaseId: "lse_D", Grace: durationpb.New(100 * time.Millisecond)}); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if status.Code(err) != codes.Unavailable {
			t.Errorf("a step that would not end: %v, want Unavailable", err)
		}
	case <-time.After(2500 * time.Millisecond):
		t.Fatal("the run still waits for a step that does not end")
	}
	if _, err := w.client.Stop(t.Context(), &runnerv1.StopRequest{LeaseId: "lse_D"}); status.Code(err) != codes.NotFound {
		t.Errorf("the lease is still held: %v", err)
	}
}

// A step stopped while its scope is made never runs.
func TestAStepStoppedBeforeItsGateOpensNeverRuns(t *testing.T) {
	w := newRunnerWorld(t)
	w.fake.onStart = func() {
		if _, err := w.client.Stop(context.Background(), &runnerv1.StopRequest{LeaseId: "lse_E"}); err != nil {
			t.Error(err)
		}
	}
	mark := filepath.Join(t.TempDir(), "ran")
	got, err := w.run(t.Context(), "lse_E", "touch", mark)
	if err != nil || got.exited.GetSignal() != "TERM" || got.unit != "" {
		t.Errorf("a step stopped before it ran: %+v, %v; want TERM and no start", got, err)
	}
	time.Sleep(200 * time.Millisecond)
	if _, err := os.Stat(mark); err == nil {
		t.Error("the stopped step ran")
	}
}

// A connection that drops while the step runs is no exit: the step may
// still run on the machine.
func TestALostConnectionIsNoExit(t *testing.T) {
	w := newRunnerWorld(t)
	done := make(chan error, 1)
	ran := filepath.Join(t.TempDir(), "ran")
	go func() {
		_, err := w.run(t.Context(), "lse_F", "sh", "-c", `touch "$1"; exec sleep 3`, "sh", ran)
		done <- err
	}()
	waitFor(t, func() bool { return exists(ran) })
	w.sshd.drop()
	select {
	case err := <-done:
		if status.Code(err) != codes.Unavailable {
			t.Errorf("a lost connection: %v, want Unavailable", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the run did not end with its connection")
	}
}

// The runner's quoting is a POSIX shell's: a machine whose login shell
// reads it otherwise is refused.
func TestRunRefusesALoginShellThatIsNotPOSIX(t *testing.T) {
	w := newRunnerWorld(t)
	w.sshd.shell = "/usr/bin/fish"
	if _, err := w.run(t.Context(), "lse_G", "true"); status.Code(err) != codes.FailedPrecondition ||
		!strings.Contains(err.Error(), "fish") {
		t.Errorf("a fish login shell: %v, want FailedPrecondition", err)
	}
}

// A machine that offers host keys of several kinds is asked for the kind
// that was granted.
func TestDialAsksForTheGrantedKindOfHostKey(t *testing.T) {
	signer, key := testKey(t)
	_, ecPriv, err := ecdsaKey()
	if err != nil {
		t.Fatal(err)
	}
	ec, err := ssh.NewSignerFromKey(ecPriv)
	if err != nil {
		t.Fatal(err)
	}
	d := startSSHD(t, signer.PublicKey(), ec)
	for name, hostKey := range map[string]ssh.PublicKey{"ed25519": d.hostKey, "ecdsa": ec.PublicKey()} {
		g := d.grants("builder-1", key)
		g["known_hosts"] = hostPort(d.addr) + " " + strings.TrimSpace(string(ssh.MarshalAuthorizedKey(hostKey)))
		cfg := mustConfigure(t, g)
		c, err := dial(t.Context(), cfg.machines["builder-1"], cfg)
		if err != nil {
			t.Errorf("only its %s key granted: %v", name, err)
			continue
		}
		_ = c.Close()
	}
}

func waitFor(t *testing.T, ok func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal("waited in vain")
}

// The runner passes the contract every runner must pass, here with its
// scopes stood in for; the integration test runs it with a real systemd.
func TestRunnerPassesTheContract(t *testing.T) {
	w := newRunnerWorld(t)
	contract.Runner(t, w.conn, "builder-1")
}

func exists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}
