//go:build integration && linux

package plugins

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	"github.com/marcelomatao/dispatchyard/internal/peercred"
)

// The test binary is its own fake plugin: started by the host, it has
// the socket's path in its environment, and serves.
func TestMain(m *testing.M) {
	if os.Getenv(EnvSocket) != "" {
		os.Exit(fakePlugin())
	}
	os.Exit(m.Run())
}

// fakePlugin says on its standard error what it was given: its
// environment and its grants. A grant of ignore_term makes it ignore
// SIGTERM.
func fakePlugin() int {
	fmt.Fprintln(os.Stderr, "env "+strings.Join(os.Environ(), " "))
	var lc net.ListenConfig
	ln, err := lc.Listen(context.Background(), "unix", os.Getenv(EnvSocket))
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	s := grpc.NewServer()
	healthpb.RegisterHealthServer(s, health.NewServer())
	pluginv1.RegisterPluginServer(s, fake{})
	_ = s.Serve(ln)
	return 0
}

type fake struct {
	pluginv1.UnimplementedPluginServer
}

func (fake) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{Name: "fake", Kind: "notifier", Version: "1.0.0"}, nil
}

func (fake) Configure(_ context.Context, r *pluginv1.ConfigureRequest) (*pluginv1.ConfigureResponse, error) {
	for _, g := range r.GetGrants() {
		fmt.Fprintf(os.Stderr, "grant %s=%s\n", g.GetNeed(), g.GetValue())
		if g.GetNeed() == "ignore_term" {
			signal.Ignore(syscall.SIGTERM)
		}
	}
	return &pluginv1.ConfigureResponse{}, nil
}

// lines collects what the host logs of its plugins.
type lines struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (l *lines) Write(b []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.Write(b)
}

func (l *lines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// waitFor waits until the log has want.
func (l *lines) waitFor(t *testing.T, want string) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
		if strings.Contains(l.String(), want) {
			return
		}
	}
	t.Fatalf("the plugin never logged %q; the log:\n%s", want, l.String())
}

const fakeManifest = `{"name":"fake","kind":"notifier","version":"1.0.0","needs":[` +
	`{"name":"channel","kind":"setting","why":"where to post"},` +
	`{"name":"token","kind":"secret","why":"to post"}]}`

// world is an installed fake plugin, approved, and a host for it.
type world struct {
	host    *Host
	log     *lines
	program string
	priv    ed25519.PrivateKey
}

func newWorld(t *testing.T, manifest string, grants map[string]string) *world {
	t.Helper()
	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin, err := os.ReadFile(self) //nolint:gosec // the test binary itself
	if err != nil {
		t.Fatal(err)
	}
	install := t.TempDir()
	program := filepath.Join(install, "fake")
	writeFile(t, install, "fake", string(bin), 0o755)
	pub, priv := newKey(t)
	writeFile(t, install, "fake.manifest.json", manifest, 0o644)
	writeFile(t, install, "fake.sig", Sign(priv, bin, []byte(manifest)), 0o644)
	// A unix socket's path is short, so the plugins' directory is too.
	dir, err := os.MkdirTemp("", "dyp")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	log := &lines{}
	return &world{log: log, program: program, priv: priv, host: &Host{
		Dir:    dir,
		Logger: slog.New(slog.NewTextHandler(log, nil)),
		Approvals: Approvals{
			Publishers: []Publisher{{Name: "us", Key: base64.StdEncoding.EncodeToString(pub)}},
			Plugins:    []Approval{{Name: "fake", Publisher: "us", Program: program, Grants: grants}},
		},
	}}
}

// grants of channel and token, from a file only its owner reads, and one
// the manifest does not need.
func grants(t *testing.T) map[string]string {
	return map[string]string{
		"channel": "#blockers",
		"token":   writeFile(t, t.TempDir(), "token", "s3cret\n", 0o600),
		"extra":   "not needed",
	}
}

// nothingStarted checks that no plugin got a directory, so none ran.
func (w *world) nothingStarted(t *testing.T) {
	t.Helper()
	entries, err := os.ReadDir(w.host.Dir)
	if err != nil || len(entries) != 0 {
		t.Errorf("the plugins' directory has %v, %v: want nothing", entries, err)
	}
	if strings.Contains(w.log.String(), "plugin says") {
		t.Errorf("a plugin ran:\n%s", w.log.String())
	}
}

func TestIntegrationAPluginGetsOnlyWhatWasApproved(t *testing.T) {
	optional := `,{"name":"colour","kind":"setting","optional":true,"why":"blue when not granted"}]}`
	w := newWorld(t, strings.Replace(fakeManifest, `]}`, optional, 1), grants(t))
	if err := w.host.Check(); err != nil {
		t.Fatalf("Check = %v", err)
	}
	p, err := w.host.Start(t.Context(), "fake")
	if err != nil {
		t.Fatal(err)
	}
	d, err := pluginv1.NewPluginClient(p.Conn).Describe(t.Context(), &pluginv1.DescribeRequest{})
	if err != nil || d.GetName() != "fake" {
		t.Fatalf("Describe = %v, %v", d, err)
	}
	w.log.waitFor(t, "grant token=s3cret")
	log := w.log.String()
	for _, want := range []string{"grant channel=#blockers", "env " + EnvSocket + "=" + p.dir + "/plugin.sock\""} {
		if !strings.Contains(log, want) {
			t.Errorf("the log lacks %q:\n%s", want, log)
		}
	}
	if strings.Contains(log, "extra") {
		t.Errorf("the plugin got a grant its manifest does not need:\n%s", log)
	}
	if strings.Contains(log, "grant colour") {
		t.Errorf("the plugin got a need that was not granted:\n%s", log)
	}
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	<-p.Exited()
	if _, err := os.Stat(p.dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the plugin's directory is still there: %v", err)
	}
}

func TestIntegrationAPluginAskingMoreThanGrantedDoesNotStart(t *testing.T) {
	more := strings.Replace(fakeManifest, `]}`, `,{"name":"api","kind":"network","why":"to post"}]}`, 1)
	w := newWorld(t, more, grants(t))
	if err := w.host.Check(); !errors.Is(err, ErrNotApproved) {
		t.Errorf("Check = %v, want ErrNotApproved", err)
	}
	if _, err := w.host.Start(t.Context(), "fake"); !errors.Is(err, ErrNotApproved) || !strings.Contains(err.Error(), "api") {
		t.Fatalf("Start = %v, want ErrNotApproved naming api", err)
	}
	w.nothingStarted(t)
	if _, err := w.host.Start(t.Context(), "other"); !errors.Is(err, ErrNotApproved) {
		t.Errorf("a plugin no one approved: %v, want ErrNotApproved", err)
	}
}

func TestIntegrationAnUnsignedPluginDoesNotStart(t *testing.T) {
	for name, spoil := range map[string]func(t *testing.T, w *world){
		"no signature": func(t *testing.T, w *world) {
			if err := os.Remove(w.program + ".sig"); err != nil {
				t.Fatal(err)
			}
		},
		"an untrusted key": func(t *testing.T, w *world) {
			_, other := newKey(t)
			bin, _ := os.ReadFile(w.program)
			writeFile(t, filepath.Dir(w.program), "fake.sig", Sign(other, bin, []byte(fakeManifest)), 0o644)
		},
		"a program changed after signing": func(t *testing.T, w *world) {
			f, err := os.OpenFile(w.program, os.O_APPEND|os.O_WRONLY, 0)
			if err != nil {
				t.Fatal(err)
			}
			_, _ = f.Write([]byte{0})
			_ = f.Close()
		},
		"a manifest changed after signing": func(t *testing.T, w *world) {
			writeFile(t, filepath.Dir(w.program), "fake.manifest.json", strings.Replace(fakeManifest,
				`"version":"1.0.0"`, `"version":"1.0.1"`, 1), 0o644)
		},
	} {
		t.Run(name, func(t *testing.T) {
			w := newWorld(t, fakeManifest, grants(t))
			spoil(t, w)
			if err := w.host.Check(); !errors.Is(err, ErrUnsigned) {
				t.Errorf("Check = %v, want ErrUnsigned", err)
			}
			if _, err := w.host.Start(t.Context(), "fake"); !errors.Is(err, ErrUnsigned) {
				t.Fatalf("Start = %v, want ErrUnsigned", err)
			}
			w.nothingStarted(t)
		})
	}
}

// A plugin that is not what its manifest says is stopped and cleared.
func TestIntegrationAPluginThatSaysItIsAnotherIsStopped(t *testing.T) {
	w := newWorld(t, strings.Replace(fakeManifest, `"1.0.0"`, `"2.0.0"`, 1), grants(t))
	if _, err := w.host.Start(t.Context(), "fake"); !errors.Is(err, ErrNotApproved) {
		t.Fatalf("Start = %v, want ErrNotApproved", err)
	}
	if entries, _ := os.ReadDir(w.host.Dir); len(entries) != 0 {
		t.Errorf("the plugin's directory is still there: %v", entries)
	}
	if strings.Contains(w.log.String(), "grant ") {
		t.Errorf("the plugin got its grants:\n%s", w.log.String())
	}
}

func TestIntegrationStopKillsAPluginThatIgnoresSIGTERM(t *testing.T) {
	m := strings.Replace(fakeManifest, `]}`, `,{"name":"ignore_term","kind":"setting","why":"test"}]}`, 1)
	g := grants(t)
	g["ignore_term"] = "yes"
	w := newWorld(t, m, g)
	w.host.StopTimeout = 200 * time.Millisecond
	p, err := w.host.Start(t.Context(), "fake")
	if err != nil {
		t.Fatal(err)
	}
	w.log.waitFor(t, "grant ignore_term=yes")
	start := time.Now()
	if err := p.Stop(); err != nil {
		t.Fatal(err)
	}
	select {
	case <-p.Exited():
	default:
		t.Fatal("Stop returned with the plugin still running")
	}
	if took := time.Since(start); took < 200*time.Millisecond {
		t.Errorf("Stop took %v: the plugin ended on SIGTERM, which it ignores", took)
	}
}

// A plugin exposed on a socket keeps its grants where it runs: a broker
// whose plugins file names only that socket uses it, a socket left by one
// that was killed is replaced, and Expose ends when the plugin does.
func TestIntegrationAPluginExposedOnASocket(t *testing.T) {
	w := newWorld(t, fakeManifest, grants(t))
	sock := filepath.Join(w.host.Dir, "s")
	expose := func(ctx context.Context) chan error {
		done := make(chan error, 1)
		go func() { done <- w.host.Expose(ctx, "fake", sock) }()
		return done
	}
	broker := &Host{Approvals: Approvals{Plugins: []Approval{{Name: "fake", Socket: sock}}}, StartTimeout: 10 * time.Second}

	writeFile(t, w.host.Dir, "s", "", 0o600) // what a killed one leaves
	ctx, cancel := context.WithCancel(t.Context())
	done := expose(ctx)
	p, err := broker.Start(t.Context(), "fake")
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = p.Stop() }()
	w.log.waitFor(t, "grant token=s3cret")
	if st, err := os.Stat(sock); err != nil || st.Mode().Perm() != 0o660 {
		t.Errorf("the socket: %v, %v; want mode 0660", st, err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Errorf("Expose ended by its context = %v", err)
	}

	// Its container starts again: the broker's connection finds it.
	done = expose(t.Context())
	again, stop := context.WithTimeout(t.Context(), 10*time.Second)
	defer stop()
	if _, err := pluginv1.NewPluginClient(p.Conn).Describe(again, &pluginv1.DescribeRequest{}, grpc.WaitForReady(true)); err != nil {
		t.Errorf("after the plugin started again: %v", err)
	}
	// The plugin's own process, found by its directory, is killed.
	entries, err := filepath.Glob(filepath.Join(w.host.Dir, "fake-*", "plugin.sock"))
	if err != nil || len(entries) != 1 {
		t.Fatalf("the plugin's socket: %v, %v", entries, err)
	}
	var d net.Dialer
	conn, err := d.DialContext(t.Context(), "unix", entries[0])
	if err != nil {
		t.Fatal(err)
	}
	pid, err := peercred.PID(conn)
	_ = conn.Close()
	if err != nil {
		t.Fatal(err)
	}
	if err := syscall.Kill(pid, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || !strings.Contains(err.Error(), "ended") {
		t.Errorf("Expose once its plugin was killed = %v", err)
	}
}
