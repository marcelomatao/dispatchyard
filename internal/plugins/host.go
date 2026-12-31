package plugins

import (
	"bufio"
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"

	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	"github.com/marcelomatao/dispatchyard/internal/peercred"
	"github.com/marcelomatao/dispatchyard/internal/plugins/sandbox"
)

// EnvSocket names the one variable a plugin starts with: the path of the
// unix socket it listens on.
const EnvSocket = "DISPATCHYARD_PLUGIN_SOCKET"

// Defaults of Host.
const (
	DefaultStartTimeout = 10 * time.Second
	DefaultStopTimeout  = 5 * time.Second
	// DefaultConnectTimeout is how long a plugin that runs elsewhere has to
	// serve: its container may start after the broker's.
	DefaultConnectTimeout = time.Minute
)

// maxProgram bounds a plugin's program.
const maxProgram = 512 << 20

// Host starts the plugins that Approvals approves.
type Host struct {
	Approvals Approvals
	// Dir is where each plugin gets a directory of its own, which only
	// the broker can enter, with its program and its socket.
	Dir string
	// Logger gets each line a plugin writes to its standard error.
	Logger       *slog.Logger
	StartTimeout time.Duration
	StopTimeout  time.Duration
	// Sandbox, when set, is the command, with its first arguments, that
	// runs each plugin in a sandbox: dispatchyard plugins sandbox. It is
	// given the plugin's rules as flags, then "--" and the program, which
	// it becomes. Nil runs a plugin as the broker's user, unconfined.
	Sandbox []string
}

// Plugin is a started plugin. Call Stop when done with it.
type Plugin struct {
	Manifest Manifest
	// Conn reaches the plugin's services.
	Conn    *grpc.ClientConn
	cmd     *exec.Cmd
	dir     string
	exited  chan struct{}
	stopper time.Duration
}

// Start checks the named plugin's signature and approval and starts it:
// a copy of the program that was checked, with an empty environment
// but for EnvSocket, in its own directory. It returns once the plugin
// serves, described itself as its manifest does, and took its grants. A
// plugin approved with a socket runs already, elsewhere: Start connects to
// it, checks its name, and its Manifest then has no needs.
func (h *Host) Start(ctx context.Context, name string) (*Plugin, error) {
	i := slices.IndexFunc(h.Approvals.Plugins, func(p Approval) bool { return p.Name == name })
	if i < 0 {
		return nil, fmt.Errorf("%w: no admin approved plugin %q", ErrNotApproved, name)
	}
	a := h.Approvals.Plugins[i]
	if a.Socket != "" {
		return h.connect(ctx, a)
	}
	program, m, err := h.verify(a)
	if err != nil {
		return nil, err
	}
	grants, err := a.granted(m)
	if err != nil {
		return nil, err
	}
	p, err := h.launch(ctx, name, program, a, m, grants)
	if err != nil {
		return nil, err
	}
	p.Manifest = m
	if err := p.ready(ctx, h.timeout(h.StartTimeout, DefaultStartTimeout), grants); err != nil {
		_ = p.Stop()
		return nil, fmt.Errorf("plugins: plugin %q: %w", name, err)
	}
	return p, nil
}

// Check checks every approved plugin's signature and grants, as Start
// would, without starting any, so that a broker refuses at start a
// plugins file that could not start them.
func (h *Host) Check() error {
	var errs []error
	for _, a := range h.Approvals.Plugins {
		if a.Socket != "" {
			continue // checked where it runs
		}
		_, m, err := h.verify(a)
		if err == nil {
			_, err = a.granted(m)
		}
		errs = append(errs, err)
	}
	return errors.Join(errs...)
}

func (h *Host) timeout(d, def time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return def
}

// verify reads the approved plugin's program, manifest and signature,
// and checks them.
func (h *Host) verify(a Approval) ([]byte, Manifest, error) {
	program, err := readBounded(a.Program, maxProgram)
	if err != nil {
		return nil, Manifest{}, fmt.Errorf("plugins: plugin %q: %w", a.Name, err)
	}
	manifest, err := readBounded(a.Program+".manifest.json", maxApprovalsFile)
	if err != nil {
		return nil, Manifest{}, fmt.Errorf("plugins: plugin %q: %w", a.Name, err)
	}
	sig, err := readBounded(a.Program+".sig", 1<<10)
	if errors.Is(err, os.ErrNotExist) {
		return nil, Manifest{}, fmt.Errorf("%w: plugin %q has no signature", ErrUnsigned, a.Name)
	} else if err != nil {
		return nil, Manifest{}, fmt.Errorf("plugins: plugin %q: %w", a.Name, err)
	}
	m, err := Verify(h.Approvals.keysOf(a.Publisher), program, manifest, string(sig))
	if err != nil {
		return nil, Manifest{}, fmt.Errorf("plugin %q: %w", a.Name, err)
	}
	if m.Name != a.Name {
		return nil, Manifest{}, fmt.Errorf("%w: plugin %q's manifest names %q", ErrNotApproved, a.Name, m.Name)
	}
	return program, m, nil
}

// launch writes program into a new directory of its own and runs it,
// sandboxed to what a, m and grants give it when the host sandboxes.
func (h *Host) launch(ctx context.Context, name string, program []byte, a Approval, m Manifest,
	grants map[string]string) (*Plugin, error) {
	dir, err := os.MkdirTemp(h.Dir, name+"-")
	if err != nil {
		return nil, fmt.Errorf("plugins: %w", err)
	}
	path := filepath.Join(dir, "plugin")
	if err := writeProgram(path, program); err != nil {
		_ = os.RemoveAll(dir)
		return nil, err
	}
	argv := []string{path}
	if len(h.Sandbox) > 0 {
		rules, err := rulesOf(dir, a, m, grants)
		if err != nil {
			_ = os.RemoveAll(dir)
			return nil, err
		}
		argv = slices.Concat(h.Sandbox, rules.Args(), []string{"--", path})
	}
	cmd, stderr, err := start(ctx, dir, argv)
	if err != nil {
		_ = os.RemoveAll(dir)
		return nil, fmt.Errorf("plugins: start plugin %q: %w", name, err)
	}
	p := &Plugin{cmd: cmd, dir: dir, exited: make(chan struct{}),
		stopper: h.timeout(h.StopTimeout, DefaultStopTimeout)}
	logger := h.Logger
	if logger == nil {
		logger = slog.New(slog.DiscardHandler)
	}
	go func() {
		logLines(logger.With("plugin", name), stderr)
		_ = cmd.Wait()
		close(p.exited)
	}()
	return p, nil
}

// start runs argv, the program or its sandbox, with an empty environment
// but for its socket, and returns it with its standard error. It tries
// again if a fork elsewhere in the broker briefly held the new program
// open for writing.
func start(ctx context.Context, dir string, argv []string) (*exec.Cmd, io.Reader, error) {
	for try := 0; ; try++ {
		// The plugin outlives Start's context; Stop ends it.
		cmd := exec.CommandContext(context.WithoutCancel(ctx), argv[0], argv[1:]...) //nolint:gosec // the program was checked against its signature
		cmd.Env = []string{EnvSocket + "=" + filepath.Join(dir, "plugin.sock")}
		cmd.Dir = dir
		stderr, err := cmd.StderrPipe()
		if err != nil {
			return nil, nil, err
		}
		err = cmd.Start()
		if err == nil {
			return cmd, stderr, nil
		}
		if !errors.Is(err, syscall.ETXTBSY) || try == 9 {
			return nil, nil, err
		}
		time.Sleep(20 * time.Millisecond)
	}
}

// rulesOf is what plugin a, in dir, may reach in its sandbox: its own
// directory, the reads its approval names, and the ports of each network
// grant of its manifest. A network grant with an address it cannot read is
// refused: the plugin would start and then reach nothing.
func rulesOf(dir string, a Approval, m Manifest, grants map[string]string) (sandbox.Rules, error) {
	r := sandbox.Rules{Dir: dir, Read: a.Reads}
	for _, n := range m.Needs {
		if n.Kind != "network" {
			continue
		}
		ports, err := portsOf(grants[n.Name])
		if err != nil {
			return sandbox.Rules{}, fmt.Errorf("%w: plugin %q: network grant %q: %w", ErrInvalid, a.Name, n.Name, err)
		}
		r.TCP = append(r.TCP, ports...)
	}
	return r, nil
}

// portsOf are the TCP ports of a network grant's addresses, each host:port
// or a URL, separated by commas or spaces.
func portsOf(grant string) ([]uint16, error) {
	var ports []uint16
	for _, addr := range strings.FieldsFunc(grant, func(r rune) bool { return r == ',' || unicode.IsSpace(r) }) {
		p := portOf(addr)
		if p == 0 {
			return nil, fmt.Errorf("%q is not host:port or a URL", addr)
		}
		ports = append(ports, p)
	}
	if len(ports) == 0 {
		return nil, errors.New("it names no address")
	}
	return ports, nil
}

// portOf is the TCP port of addr, host:port or a URL, or 0.
func portOf(addr string) uint16 {
	port := ""
	if u, err := url.Parse(addr); err == nil && u.Host != "" {
		port = cmp.Or(u.Port(), map[string]string{"https": "443", "http": "80"}[u.Scheme])
	} else if _, p, err := net.SplitHostPort(addr); err == nil {
		port = p
	}
	p, err := strconv.ParseUint(port, 10, 16)
	if err != nil {
		return 0
	}
	return uint16(p)
}

func writeProgram(path string, program []byte) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o500) //nolint:gosec // a new file in our own directory
	if err != nil {
		return fmt.Errorf("plugins: %w", err)
	}
	if _, err := f.Write(program); err != nil {
		_ = f.Close()
		return fmt.Errorf("plugins: %w", err)
	}
	return f.Close()
}

// The bounds on what a plugin's stderr puts in the broker's log.
const (
	// maxLogLine is the longest line logged; a longer one is cut there.
	maxLogLine = 64 << 10
	// logLinesPerMinute is how many lines are logged a minute; the rest
	// of that minute's are counted and dropped, and the count is logged.
	logLinesPerMinute = 600
)

// logLines logs each line r gives, until it ends: each cut at maxLogLine,
// and at most logLinesPerMinute a minute, saying how many it dropped.
func logLines(logger *slog.Logger, r io.Reader) {
	logLinesAt(logger, r, time.Now)
}

func logLinesAt(logger *slog.Logger, r io.Reader, now func() time.Time) {
	br := bufio.NewReaderSize(r, 4<<10)
	window, logged, dropped := now(), 0, 0
	sayDropped := func() {
		if dropped > 0 {
			logger.Warn("plugin said more than the log takes", "dropped_lines", dropped)
			dropped = 0
		}
	}
	for {
		line, cut, err := readLine(br, maxLogLine)
		if line != "" || cut || err == nil {
			if t := now(); t.Sub(window) >= time.Minute {
				sayDropped()
				window, logged = t, 0
			}
			if logged < logLinesPerMinute {
				logged++
				if cut {
					logger.Info("plugin says", "line", line, "cut_at_bytes", maxLogLine)
				} else {
					logger.Info("plugin says", "line", line)
				}
			} else {
				dropped++
			}
		}
		if err != nil {
			sayDropped()
			return
		}
	}
}

// readLine reads one line from br without its newline, keeping at most
// limit bytes of it and reading past the rest; cut says it was cut. At the
// end of br it returns io.EOF, with the last line if it had no newline.
func readLine(br *bufio.Reader, limit int) (line string, cut bool, err error) {
	var b []byte
	for {
		part, more, err := br.ReadLine()
		if room := limit - len(b); len(part) > room {
			b, cut = append(b, part[:room]...), true
		} else {
			b = append(b, part...)
		}
		if err != nil || !more {
			return string(b), cut, err
		}
	}
}

func readBounded(path string, limit int64) ([]byte, error) {
	f, err := os.Open(path) //nolint:gosec // the admin names the plugin's path
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	b, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(b)) > limit {
		return nil, fmt.Errorf("%s is too large", path)
	}
	return b, nil
}

// connect returns the plugin that a's socket reaches, once it serves and
// says it is a's.
func (h *Host) connect(ctx context.Context, a Approval) (*Plugin, error) {
	p := &Plugin{exited: make(chan struct{})}
	ctx, cancel := context.WithTimeout(ctx, h.timeout(h.StartTimeout, DefaultConnectTimeout))
	defer cancel()
	d, err := p.describe(ctx, func(ctx context.Context) (net.Conn, error) {
		var d net.Dialer
		return d.DialContext(ctx, "unix", a.Socket)
	})
	if err == nil && d.GetName() != a.Name {
		err = fmt.Errorf("%w: it says it is %q", ErrNotApproved, d.GetName())
	}
	if err != nil {
		_ = p.Stop()
		return nil, fmt.Errorf("plugins: plugin %q at %s: %w", a.Name, a.Socket, err)
	}
	p.Manifest = Manifest{Name: d.GetName(), Kind: d.GetKind(), Version: d.GetVersion()}
	return p, nil
}

// describe connects with dial, waits for the plugin to serve, and returns
// what it says it is.
func (p *Plugin) describe(ctx context.Context, dial func(context.Context) (net.Conn, error)) (*pluginv1.DescribeResponse, error) {
	conn, err := grpc.NewClient("passthrough:///plugin",
		grpc.WithTransportCredentials(insecure.NewCredentials()),
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return dial(ctx) }))
	if err != nil {
		return nil, err
	}
	p.Conn = conn
	started := time.Now()
	health := healthpb.NewHealthClient(conn)
	for {
		r, err := health.Check(ctx, &healthpb.HealthCheckRequest{})
		if err == nil && r.GetStatus() == healthpb.HealthCheckResponse_SERVING {
			break
		}
		select {
		case <-p.exited:
			return nil, errors.New("it exited before it served")
		case <-ctx.Done():
			return nil, fmt.Errorf("it did not serve within %v", time.Since(started).Round(time.Millisecond))
		case <-time.After(50 * time.Millisecond):
		}
	}
	return pluginv1.NewPluginClient(conn).Describe(ctx, &pluginv1.DescribeRequest{})
}

// ready waits for the plugin to serve, then checks what it says it is
// and hands it its grants.
func (p *Plugin) ready(ctx context.Context, timeout time.Duration, grants map[string]string) error {
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	d, err := p.describe(ctx, func(ctx context.Context) (net.Conn, error) {
		return p.dial(ctx, filepath.Join(p.dir, "plugin.sock"))
	})
	if err != nil {
		return err
	}
	if d.GetName() != p.Manifest.Name || d.GetKind() != p.Manifest.Kind || d.GetVersion() != p.Manifest.Version {
		return fmt.Errorf("%w: it says it is %s %s %s, and its manifest %s %s %s", ErrNotApproved,
			d.GetName(), d.GetKind(), d.GetVersion(), p.Manifest.Name, p.Manifest.Kind, p.Manifest.Version)
	}
	req := &pluginv1.ConfigureRequest{}
	for _, n := range p.Manifest.Needs {
		if v, ok := grants[n.Name]; ok { // an optional need may have none
			req.Grants = append(req.Grants, &pluginv1.Grant{Need: n.Name, Value: v})
		}
	}
	_, err = pluginv1.NewPluginClient(p.Conn).Configure(ctx, req)
	return err
}

// dial connects to the plugin's socket and checks that the process
// listening there is the plugin.
func (p *Plugin) dial(ctx context.Context, sock string) (net.Conn, error) {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", sock)
	if err != nil {
		return nil, err
	}
	pid, err := peercred.PID(conn)
	if err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("plugins: who listens on the socket: %w", err)
	}
	if pid != p.cmd.Process.Pid {
		_ = conn.Close()
		return nil, fmt.Errorf("plugins: process %d listens on the socket, not the plugin", pid)
	}
	return conn, nil
}

// Stop asks the plugin to end, kills it if it has not within the stop
// timeout, and removes its directory. A plugin that runs elsewhere it only
// leaves.
func (p *Plugin) Stop() error {
	if p.Conn != nil {
		_ = p.Conn.Close()
	}
	if p.cmd == nil {
		return nil
	}
	_ = p.cmd.Process.Signal(syscall.SIGTERM)
	select {
	case <-p.exited:
	case <-time.After(p.stopper):
		_ = p.cmd.Process.Kill()
		<-p.exited
	}
	return os.RemoveAll(p.dir)
}

// Exited is closed once the plugin's process has ended, and never for a
// plugin that runs elsewhere, whose Conn connects again when it is back.
func (p *Plugin) Exited() <-chan struct{} { return p.exited }
