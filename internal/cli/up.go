package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"os"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/observe"
	"github.com/marcelomatao/dispatchyard/internal/server"
)

// maxLog is how large broker.log grows before the next start puts it aside.
const maxLog = 10 << 20

// upFlags adds up's flags to fs: a broker for one person on their own
// computer, set up on the first start.
func upFlags(fs *flag.FlagSet) runFunc {
	dir := fs.String("home", "", "the `folder` of the broker's log, keys, settings and sockets (default $"+homeEnv+
		", then ~/.dispatchyard)")
	customerID := fs.String("customer", "", "on the first start, the `id` of the install's one customer, which can't change later: "+
		"choose one of your own if you may move to a cluster one day (default local)")
	name := fs.String("machine", "", "the `name` of this computer in the broker (default its host name)")
	metrics := fs.String("metrics-addr", "", "loopback `host:port` for the Prometheus metrics page (default none)")
	return func(ctx context.Context, version string, stdout, stderr io.Writer) int {
		h, err := findHome(*dir)
		if err == nil && *customerID != "" && !customer.ValidID(eventlog.CustomerID(*customerID)) {
			err = fmt.Errorf("--customer %q is not an id: 1 to 63 lower-case letters, digits and hyphens, starting with a letter", *customerID)
		}
		if err == nil {
			err = h.make()
		}
		if err != nil {
			printf(stderr, "dispatchyard up: %v\n", err)
			return 2
		}
		if answers(ctx, h.adminSocket()) {
			printf(stdout, "Dispatchyard is running already, from %s.\n\n%s", h, connectText(h))
			return 0
		}
		first, err := h.firstSettings(*customerID)
		if err != nil {
			printf(stderr, "dispatchyard up: %v\n", err)
			return 2
		}
		s, err := h.load()
		if err == nil && s.Mode != config.ModeLocal {
			err = fmt.Errorf("%s is not for local mode: run it with dispatchyard server --config", h.settings())
		}
		if err == nil && *customerID != "" && cmp.Or(s.Customer, localCustomer) != *customerID {
			err = fmt.Errorf("this install's customer is %s, which can't change: leave --customer out, or name another folder with --home",
				cmp.Or(s.Customer, localCustomer))
		}
		if err != nil {
			printf(stderr, "dispatchyard up: %v\n", err)
			return 2
		}
		file, err := h.openLog()
		if err != nil {
			printf(stderr, "dispatchyard up: %v\n", err)
			return 1
		}
		defer func() { _ = file.Close() }()

		r := localRun{
			// The ports answer only Health; everything else goes through
			// the sockets, so any free ones do.
			GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0", MetricsAddr: *metrics,
			Socket: h.adminSocket(), MCPSocket: h.mcpSocket(), DataDir: s.DataDir, Settings: &s,
			Machine: machineName(cmp.Or(*name, hostName())),
		}
		r.Ready = func(server.Addrs) {
			printf(stdout, "%s", upText(h, r.Machine, first))
		}
		code := r.run(ctx, "up", version, stderr, observe.NewLogger(teeErrors{file, stderr}, nil))
		if code != 0 {
			printf(stderr, "dispatchyard up: the broker stopped; its log is %s\n", h.log())
			return code
		}
		printf(stdout, "Dispatchyard stopped.\n")
		return 0
	}
}

// answers reports whether a broker answers on the socket at path.
func answers(ctx context.Context, path string) bool {
	d := net.Dialer{Timeout: time.Second}
	conn, err := d.DialContext(ctx, "unix", path)
	if err != nil {
		return false
	}
	_ = conn.Close()
	return true
}

// firstSettings writes h's settings file on the first start, and reports
// whether it did. It writes a temporary file and links it in under the
// settings' name, so a start that is cut short leaves none or all of it.
func (h home) firstSettings(id string) (bool, error) {
	if _, err := os.Lstat(h.settings()); !errors.Is(err, os.ErrNotExist) {
		return false, err
	}
	b, err := json.MarshalIndent(map[string]string{
		"mode": string(config.ModeLocal), "data_dir": string(h), "customer": cmp.Or(id, localCustomer),
	}, "", "  ")
	if err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(string(h), ".settings-*") // mode 0600
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name()) //nolint:errcheck // a leftover holds only these settings
	_, err = tmp.Write(append(b, '\n'))
	if err == nil {
		err = tmp.Sync()
	}
	if err := errors.Join(err, tmp.Close()); err != nil {
		return false, err
	}
	if err := os.Link(tmp.Name(), h.settings()); errors.Is(err, os.ErrExist) {
		return false, nil // another start was first
	} else if err != nil {
		return false, err
	}
	return true, h.sync()
}

// sync makes h's entries durable.
func (h home) sync() error {
	d, err := os.Open(string(h))
	if err != nil {
		return err
	}
	return errors.Join(d.Sync(), d.Close())
}

// load reads h's settings, and says what to do about a file that is empty
// or is not JSON.
func (h home) load() (config.Settings, error) {
	if b, err := os.ReadFile(h.settings()); err == nil && !json.Valid(b) {
		return config.Settings{}, fmt.Errorf("the settings file %s is empty or is not whole JSON: if you changed it, correct it; if you never did, "+
			"remove it and run dispatchyard up again, with the same --customer if you gave one the first time", h.settings())
	}
	return config.Load(h.settings(), os.Environ())
}

// openLog opens h's broker.log, after putting a large one aside.
func (h home) openLog() (*os.File, error) {
	if info, err := os.Stat(h.log()); err == nil && info.Size() > maxLog {
		if err := os.Rename(h.log(), h.log()+".1"); err != nil {
			return nil, err
		}
	}
	return os.OpenFile(h.log(), os.O_WRONLY|os.O_CREATE|os.O_APPEND, 0o600)
}

// teeErrors writes every log line to all, and the errors' message to
// people too: a broker that does not start says why where it was started.
type teeErrors struct{ all, people io.Writer }

func (t teeErrors) Write(line []byte) (int, error) {
	var l struct {
		Level, Msg, Err string
	}
	if bytes.Contains(line, []byte(`"level":"ERROR"`)) && json.Unmarshal(line, &l) == nil {
		printf(t.people, "dispatchyard up: %s: %s\n", cleanLine(l.Msg), cleanLine(l.Err))
	}
	return t.all.Write(line)
}

func hostName() string {
	name, err := os.Hostname()
	if err != nil {
		return ""
	}
	name, _, _ = strings.Cut(name, ".")
	return name
}

// machineName is name in the letters a machine's name has everywhere:
// lower-case letters, digits and hyphens.
func machineName(name string) string {
	name = strings.Trim(strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9':
			return r
		case r >= 'A' && r <= 'Z':
			return r + 'a' - 'A'
		}
		return '-'
	}, name), "-")
	if name = name[:min(len(name), 63)]; name == "" {
		return "this-computer"
	}
	return name
}

// upText is what up says once the broker runs.
func upText(h home, machine string, first bool) string {
	var b strings.Builder
	if first {
		fmt.Fprintf(&b, "Dispatchyard is set up and running.\n\nIts log, keys and settings are in %s: keep that folder, and show it to no one.\n", h)
	} else {
		fmt.Fprintf(&b, "Dispatchyard is running from %s.\n", h)
	}
	fmt.Fprintf(&b, "It gives agents' builds and tests this computer's room, as %s.\n\n%s\nPress Ctrl-C to stop it.\n", machine, connectText(h))
	return b.String()
}

// connectText is how agents and people reach the broker of h. The commands
// name its socket, so they reach it whatever the environment of the terminal
// they are run in and whichever broker its person signed in to; an agent's
// settings leave it out for the usual folder, where mcp looks by itself.
func connectText(h home) string {
	program, err := os.Executable()
	if err != nil {
		program = "dispatchyard"
	}
	args := []string{"mcp"}
	if usual, err := usualHome(); err != nil || usual != h {
		args = append(args, "--socket", h.mcpSocket())
	}
	agent, _ := json.Marshal(map[string]any{"mcpServers": map[string]any{
		"dispatchyard": map[string]any{"command": program, "args": args},
	}})
	return fmt.Sprintf("Connect an agent that speaks MCP by adding this to its MCP settings:\n\n  %s\n\n"+
		"See what agents wait for, and answer, in another terminal:\n\n"+
		"  %[2]s blockers list %[3]s\n  %[2]s blockers show %[3]s ID\n  %[2]s blockers answer %[3]s --option NUMBER ID\n",
		agent, shellWord(program), "--socket "+shellWord(h.adminSocket()))
}

// shellWord makes s one word to a POSIX shell, in quotes where it needs them.
func shellWord(s string) string {
	plain := func(r rune) bool {
		return r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("/._-+:@%,", r)
	}
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool { return !plain(r) }) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
