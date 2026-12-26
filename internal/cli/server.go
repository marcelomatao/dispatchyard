package cli

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
	"github.com/marcelomatao/dispatchyard/internal/checkpoint"
	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/customer"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/agent"
	"github.com/marcelomatao/dispatchyard/internal/identity/oidc"
	"github.com/marcelomatao/dispatchyard/internal/leader"
	"github.com/marcelomatao/dispatchyard/internal/node"
	"github.com/marcelomatao/dispatchyard/internal/observe"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
	"github.com/marcelomatao/dispatchyard/internal/server"
	"github.com/marcelomatao/dispatchyard/internal/store/postgres"
	"github.com/marcelomatao/dispatchyard/internal/store/sqlite"
	grpctransport "github.com/marcelomatao/dispatchyard/internal/transport/grpc"
)

// serverFlags adds the server command's flags to fs.
func serverFlags(fs *flag.FlagSet) runFunc {
	grpcAddr := fs.String("grpc-addr", "127.0.0.1:7070",
		"loopback `host:port` for the gRPC admin API (port 0 picks a free port)")
	httpAddr := fs.String("http-addr", "127.0.0.1:7080",
		"loopback `host:port` for the admin API's JSON gateway (port 0 picks a free port)")
	metricsAddr := fs.String("metrics-addr", "127.0.0.1:7090",
		"loopback `host:port` for the Prometheus metrics page, /metrics "+
			"(port 0 picks a free port; empty serves none)")
	socket := fs.String("socket", "",
		"`path` of a Unix socket to serve the gRPC admin API on as well, to this "+
			"user's own processes only, who call as the install's operator; the "+
			"loopback ports answer only Health. Its directory is made with mode 0700 "+
			"when missing, and refused when other users can reach it (empty serves none)")
	mcpSocket := fs.String("mcp-socket", "",
		"`path` of a Unix socket to serve the MCP tools on to agents, over streamable "+
			"HTTP at /mcp, to this user's own processes only, with the same checks as "+
			"--socket; agents started as a command reach it through `dispatchyard mcp` "+
			"(empty serves none)")
	dataDir := fs.String("data-dir", "",
		"`folder` of the local-mode event log, events.db, where agents' sessions and "+
			"blockers are recorded, of the keys blockers are sealed with, master.key and "+
			"keys/, of the key answers are signed with, answer.key, and of the signed "+
			"checkpoints of the log, checkpoints/, with the key they are signed with, "+
			"checkpoint.key, whose public half, checkpoint.pub, log verify --checkpoint-key "+
			"takes; made on the first start for this user only; made with mode 0700 when "+
			"missing (empty: register, heartbeat, raise_blocker and wait_for_answer are not available). "+
			"Settings with data_dir set it too")
	customerID := fs.String("customer", "",
		"the `id` of this install's one customer, fixed once the log has events: choose one "+
			"that no other install uses if the log may move to a cluster one day (default local). "+
			"Settings with customer set it too")
	configPath := fs.String("config", "",
		"`path` of a JSON settings file; with it, or with DISPATCHYARD_MODE set, the "+
			"settings (and their DISPATCHYARD_ variables) decide the mode. Cluster mode "+
			"serves on its listen address, over TLS, with sign-in for people")
	machine := fs.String("machine", "",
		"report this computer's room to the broker as the machine of this `name`, and let dispatchyard exec "+
			"start the steps of leases on it (empty reports none)")
	return func(ctx context.Context, version string, _, stderr io.Writer) int {
		r := localRun{GRPCAddr: *grpcAddr, HTTPAddr: *httpAddr, MetricsAddr: *metricsAddr, Socket: *socket, MCPSocket: *mcpSocket,
			DataDir: *dataDir, Customer: *customerID, Machine: *machine}
		if *configPath != "" || os.Getenv("DISPATCHYARD_MODE") != "" {
			s, err := config.Load(*configPath, os.Environ())
			if err != nil {
				printf(stderr, "dispatchyard server: %v\n", err)
				return 2
			}
			if s.Mode == config.ModeCluster {
				return runCluster(ctx, fs, s, version, stderr)
			}
			r.Settings = &s
		}
		// Every line, request lines included, goes through the masking.
		return r.run(ctx, "server", version, stderr, observe.NewLogger(stderr, nil))
	}
}

// localRun is what a local-mode broker runs with.
type localRun struct {
	GRPCAddr, HTTPAddr, MetricsAddr, Socket, MCPSocket, DataDir, Customer string
	// Machine is the name this computer's room is reported as, or empty.
	Machine string
	// Settings are the settings file's, or nil with none.
	Settings *config.Settings
	// Ready, when set, is called once the broker listens.
	Ready func(server.Addrs)
}

// run runs the broker until ctx is done, for command, and returns the
// process exit code. Usage errors go to stderr, all else to log.
func (r localRun) run(ctx context.Context, command, version string, stderr io.Writer, log *slog.Logger) int {
	var policyFile, copyFile, notifierName, accountsName string
	var settings config.Settings
	var at pluginPlace
	if r.Settings != nil {
		s := *r.Settings
		if r.DataDir == "" {
			r.DataDir = s.DataDir
		}
		if r.Customer == "" {
			r.Customer = s.Customer
		}
		policyFile, copyFile = s.LeasePolicyFile, s.CheckpointCopyFile
		notifierName, accountsName, settings = s.NotifierPlugin, s.ModelAccountsPlugin, s
		var err error
		if err = checkPlugins(s.PluginsFile, s.PluginsDir); err != nil {
			printf(stderr, "dispatchyard %s: %v\n", command, err)
			return 2
		}
		if at, err = placePlugins(s); err != nil {
			printf(stderr, "dispatchyard %s: %v\n", command, err)
			return 2
		}
	}
	local := cmp.Or(eventlog.CustomerID(r.Customer), localCustomer)
	if !customer.ValidID(local) {
		printf(stderr, "dispatchyard %s: --customer %q is not an id: 1 to 63 lower-case letters, "+
			"digits and hyphens, starting with a letter\n", command, local)
		return 2
	}
	copyOpts, copying, err := config.LoadCheckpointCopy(copyFile)
	if err != nil {
		printf(stderr, "dispatchyard %s: %v\n", command, err)
		return 2
	}
	policy, err := config.LoadLeasePolicy(policyFile)
	if err != nil {
		printf(stderr, "dispatchyard %s: %v\n", command, err)
		return 2
	}
	addrs := []string{r.GRPCAddr, r.HTTPAddr}
	if r.MetricsAddr != "" {
		addrs = append(addrs, r.MetricsAddr)
	}
	for _, addr := range addrs {
		if err := server.CheckLoopback(addr); err != nil {
			printf(stderr, "dispatchyard %s: %v: until sign-in is built, "+
				"the server listens on loopback only\n", command, err)
			return 2
		}
	}
	owner, ok := localOwner()
	if !ok {
		printf(stderr, "dispatchyard %s: this system gives no user id for the local owner\n", command)
		return 1
	}
	if r.Socket == "" {
		log.WarnContext(ctx, "no --socket: only Health can be called, since the loopback "+
			"ports cannot tell who calls; the owner's calls go through the socket")
	}
	store, err := openLocalLog(ctx, r.DataDir)
	if err != nil {
		log.ErrorContext(ctx, "open the event log", "err", err)
		return 1
	}
	var sessions server.AgentSessions
	var checkpoints server.Checkpoints
	if store == nil {
		log.WarnContext(ctx, "no --data-dir: the broker keeps no event log, so the MCP tools "+
			"register, heartbeat, raise_blocker and wait_for_answer are not available")
	} else {
		defer func() {
			if err := store.Close(); err != nil {
				log.ErrorContext(ctx, "close the event log", "err", err)
			}
		}()
		if err := checkLocalCustomer(ctx, store, local); err != nil {
			log.ErrorContext(ctx, "open the event log", "err", err)
			return 1
		}
		sessions.Store, sessions.Policy = store, policy
		if sessions.Keys, err = openLocalKeys(r.DataDir); err != nil {
			log.ErrorContext(ctx, "open the keys that seal blockers", "err", err)
			return 1
		}
		if sessions.Signer, err = openLocalAnswerKey(r.DataDir); err != nil {
			log.ErrorContext(ctx, "open the key that signs answers", "err", err)
			return 1
		}
		log.InfoContext(ctx, "answers are signed with the broker's key", "key_id", sessions.Signer.KeyID())
		notifier, stopNotifier, err := openNotifier(ctx, at, notifierName, "", log)
		if err != nil {
			log.ErrorContext(ctx, "server failed", "err", err)
			return 1
		}
		defer stopNotifier()
		if notifier != nil {
			sessions.Raised = notifier.Raised
		}
		stopAccounts, err := openModelAccounts(ctx, at, accountsName, &sessions, log)
		if err != nil {
			log.ErrorContext(ctx, "server failed", "err", err)
			return 1
		}
		defer stopAccounts()
		stopPolicies, err := openPolicies(ctx, at, settings.Policies(), &sessions, log)
		if err != nil {
			log.ErrorContext(ctx, "server failed", "err", err)
			return 1
		}
		defer stopPolicies()
		stopSpeakers, err := openSpeakers(ctx, at, settings.SpokenAgents(), &sessions, log)
		if err != nil {
			log.ErrorContext(ctx, "server failed", "err", err)
			return 1
		}
		defer stopSpeakers()
		if err := openJudgment(settings, &sessions); err != nil {
			log.ErrorContext(ctx, "server failed", "err", err)
			return 1
		}
		if checkpoints, err = openLocalCheckpoints(r.DataDir); err != nil {
			log.ErrorContext(ctx, "open the key that signs checkpoints of the log", "err", err)
			return 1
		}
		if copying {
			if checkpoints.Copy, err = checkpoint.NewLockedCopy(ctx, copyOpts); err != nil {
				log.ErrorContext(ctx, "reach the bucket checkpoints are copied to", "err", err)
				return 1
			}
		}
	}
	var here *server.ThisMachine
	if r.Machine != "" {
		here = &server.ThisMachine{Name: r.Machine, Meter: node.NewMeter(cmp.Or(r.DataDir, "/"), log)}
	}
	err = server.Run(ctx, server.Config{
		GRPCAddr:      r.GRPCAddr,
		HTTPAddr:      r.HTTPAddr,
		MetricsAddr:   r.MetricsAddr,
		SocketPath:    r.Socket,
		MCPSocketPath: r.MCPSocket,
		Version:       version,
		Customer:      local,
		Sessions:      sessions,
		Checkpoints:   checkpoints,
		Authenticator: owner,
		Logger:        log,
		Machine:       here,
		Ready:         r.Ready,
	})
	if err != nil {
		log.ErrorContext(ctx, "server failed", "err", err)
		return 1
	}
	return 0
}

// localOwner returns the authenticator of local mode: a call through the
// socket from this process's own user runs as the operator of the
// single-user install (role.LocalOwner); any other call has no identity.
func localOwner() (grpctransport.LocalOwner, bool) {
	uid := os.Geteuid()
	if uid < 0 || uint64(uid) > math.MaxUint32 {
		return grpctransport.LocalOwner{}, false
	}
	return grpctransport.LocalOwner{UID: uint32(uid)}, true
}

// openLocalLog opens the local-mode event log in dir, making dir with mode
// 0700 when it is missing. It returns nil for an empty dir.
func openLocalLog(ctx context.Context, dir string) (*sqlite.Store, error) {
	if dir == "" {
		return nil, nil
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, fmt.Errorf("event log: %w", err)
	}
	store, err := sqlite.Open(ctx, filepath.Join(dir, "events.db"))
	if err != nil {
		return nil, fmt.Errorf("event log: %w", err)
	}
	return store, nil
}

// checkLocalCustomer refuses a local log that is another customer's: its
// events, and what is sealed and signed in them, are bound to that id.
func checkLocalCustomer(ctx context.Context, store *sqlite.Store, local eventlog.CustomerID) error {
	has, err := store.Customers(ctx)
	if err != nil {
		return err
	}
	if len(has) == 0 || slices.Contains(has, local) {
		return nil
	}
	return fmt.Errorf("the log is customer %q's, not %q's: start the broker with --customer %s", has[0], local, has[0])
}

// openLocalKeys returns the keyring of local mode, in dir: the master key
// in master.key and each customer's wrapped key under keys/, both made for
// this user only on the first start. Keeping the master key beside the log
// it protects suits one person's machine; the vault takes it in a later
// phase. It returns nil for an empty dir.
func openLocalKeys(dir string) (*sealing.Keyring, error) {
	if dir == "" {
		return nil, nil
	}
	path := filepath.Join(dir, "master.key")
	master, err := sealing.LoadMasterKey(path)
	if errors.Is(err, fs.ErrNotExist) {
		master, err = sealing.GenerateMasterKey(path)
	}
	if err != nil {
		return nil, err
	}
	store, err := sealing.OpenFileKeyStore(filepath.Join(dir, "keys"))
	if err != nil {
		return nil, err
	}
	return sealing.NewKeyring(master, store), nil
}

// openLocalAnswerKey returns the signer of local mode's answers, with the
// key in dir/answer.key, made for this user only (mode 0600) on the first
// start and refused when group or others may use it. Keeping it beside the
// log suits one person's machine, as the master key does. It returns nil
// for an empty dir.
func openLocalAnswerKey(dir string) (*answer.Signer, error) {
	if dir == "" {
		return nil, nil
	}
	path := filepath.Join(dir, "answer.key")
	s, err := answer.LoadKeyFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		s, err = answer.GenerateKeyFile(path)
	}
	return s, err
}

// localCheckpointKeyID is the id of local mode's checkpoint key, so its
// files are checkpoint.key and checkpoint.pub.
const localCheckpointKeyID = "checkpoint"

// openLocalCheckpoints returns the checkpoints of local mode, in dir: the
// key that signs them, checkpoint.key (mode 0600) with its public half,
// checkpoint.pub, beside it, made on the first start and refused when group
// or others may use it, and the folder they are written to, checkpoints/
// (mode 0700). Kept beside the log, they catch a log changed behind the
// broker's back by a program that knows nothing of them; whoever owns the
// data dir can change both. It returns nothing for an empty dir.
func openLocalCheckpoints(dir string) (server.Checkpoints, error) {
	if dir == "" {
		return server.Checkpoints{}, nil
	}
	signer, err := checkpoint.LoadSigner(dir, localCheckpointKeyID)
	if errors.Is(err, fs.ErrNotExist) {
		signer, err = checkpoint.GenerateKey(dir, localCheckpointKeyID)
	}
	if err != nil {
		return server.Checkpoints{}, err
	}
	store, err := checkpoint.NewFolderStore(filepath.Join(dir, "checkpoints"))
	if err != nil {
		return server.Checkpoints{}, err
	}
	return server.Checkpoints{Signer: signer, Store: store}, nil
}

// openClusterCheckpoints returns the checkpoints of cluster mode: the key
// in checkpoint_key_file, ID.key, which must exist, readable by its owner
// only, since whoever verifies the log trusts its public half already, so
// a broker never makes its own; and the folder checkpoint_dir, made for its
// owner only when missing.
func openClusterCheckpoints(s config.Settings) (server.Checkpoints, error) {
	dir, file := filepath.Split(s.CheckpointKeyFile)
	signer, err := checkpoint.LoadSigner(dir, strings.TrimSuffix(file, ".key"))
	if err != nil {
		return server.Checkpoints{}, fmt.Errorf("open the key that signs checkpoints: %w; "+
			"make one with dispatchyard keys checkpoint", err)
	}
	store, err := checkpoint.NewFolderStore(s.CheckpointDir)
	if err != nil {
		return server.Checkpoints{}, err
	}
	return server.Checkpoints{Signer: signer, Store: store}, nil
}

// localFlags are the server flags of local mode only.
var localFlags = []string{"grpc-addr", "http-addr", "metrics-addr", "socket", "mcp-socket", "data-dir", "machine"}

// runCluster runs a cluster-mode server with settings s, which Load checked.
func runCluster(ctx context.Context, fs *flag.FlagSet, s config.Settings, version string, stderr io.Writer) int {
	var set []string
	fs.Visit(func(f *flag.Flag) {
		for _, name := range localFlags {
			if f.Name == name {
				set = append(set, "--"+name)
			}
		}
	})
	if len(set) > 0 {
		printf(stderr, "dispatchyard server: %s: these flags are for local mode; "+
			"cluster mode serves on the listen setting only\n", strings.Join(set, ", "))
		return 2
	}
	roles, err := config.LoadRoles(s.RolesFile)
	if err != nil {
		printf(stderr, "dispatchyard server: %v\n", err)
		return 2
	}
	agents, err := config.LoadAgents(s.AgentsFile, s.AuthServers())
	if err != nil {
		printf(stderr, "dispatchyard server: %v\n", err)
		return 2
	}
	policy, err := config.LoadLeasePolicy(s.LeasePolicyFile)
	if err != nil {
		printf(stderr, "dispatchyard server: %v\n", err)
		return 2
	}
	if err := checkPlugins(s.PluginsFile, s.PluginsDir); err != nil {
		printf(stderr, "dispatchyard server: %v\n", err)
		return 2
	}
	at, err := placePlugins(s)
	if err != nil {
		printf(stderr, "dispatchyard server: %v\n", err)
		return 2
	}
	copyOpts, copying, err := config.LoadCheckpointCopy(s.CheckpointCopyFile)
	if err != nil {
		printf(stderr, "dispatchyard server: %v\n", err)
		return 2
	}
	machineCA, _, err := config.LoadMachineCA(s.MachineCACertFile, s.MachineCAKeyFile)
	if err != nil {
		printf(stderr, "dispatchyard server: %v\n", err)
		return 2
	}
	nodes, err := config.LoadMachineClusters(s.MachineClustersFile)
	if err != nil {
		printf(stderr, "dispatchyard server: %v\n", err)
		return 2
	}
	log := observe.NewLogger(stderr, nil)
	checkpoints, err := openClusterCheckpoints(s)
	if err != nil {
		log.ErrorContext(ctx, "server failed", "err", err)
		return 1
	}
	if copying {
		if checkpoints.Copy, err = checkpoint.NewLockedCopy(ctx, copyOpts); err != nil {
			log.ErrorContext(ctx, "reach the bucket checkpoints are copied to", "err", err)
			return 1
		}
	}
	signIn, err := signInConfig(s)
	if err != nil {
		log.ErrorContext(ctx, "server failed", "err", err)
		return 1
	}
	vault, err := openVault(ctx, s, at, log)
	if err != nil {
		log.ErrorContext(ctx, "server failed", "err", err)
		return 1
	}
	defer vault.close()
	sessions, people, closeSessions, err := openClusterSessions(ctx, s, vault)
	if err != nil {
		log.ErrorContext(ctx, "server failed", "err", err)
		return 1
	}
	defer closeSessions()
	notifier, stopNotifier, err := openNotifier(ctx, at, s.NotifierPlugin, s.PublicURL, log)
	if err != nil {
		log.ErrorContext(ctx, "server failed", "err", err)
		return 1
	}
	defer stopNotifier()
	if notifier != nil {
		sessions.Raised = notifier.Raised
	}
	runners, stopRunners, err := openRunners(ctx, at, s.RunnerPlugins(), log)
	if err != nil {
		log.ErrorContext(ctx, "server failed", "err", err)
		return 1
	}
	defer stopRunners()
	sessions.Runners = runners
	stopAccounts, err := openModelAccounts(ctx, at, s.ModelAccountsPlugin, &sessions, log)
	if err != nil {
		log.ErrorContext(ctx, "server failed", "err", err)
		return 1
	}
	defer stopAccounts()
	stopPolicies, err := openPolicies(ctx, at, s.Policies(), &sessions, log)
	if err != nil {
		log.ErrorContext(ctx, "server failed", "err", err)
		return 1
	}
	defer stopPolicies()
	stopSpeakers, err := openSpeakers(ctx, at, s.SpokenAgents(), &sessions, log)
	if err != nil {
		log.ErrorContext(ctx, "server failed", "err", err)
		return 1
	}
	defer stopSpeakers()
	if err := openJudgment(s, &sessions); err != nil {
		log.ErrorContext(ctx, "server failed", "err", err)
		return 1
	}
	signIn.Store, sessions.Policy = people, policy
	leading, err := clusterLeading(sessions)
	if err != nil {
		log.ErrorContext(ctx, "server failed", "err", err)
		return 1
	}
	err = server.RunCluster(ctx, server.ClusterConfig{
		Listen:      s.Listen,
		TLSCertFile: s.TLSCertFile,
		TLSKeyFile:  s.TLSKeyFile,
		SignIn:      signIn,
		Roles:       roles,
		Agents: agent.Config{
			Resource:             s.MCPResource,
			AuthorizationServers: s.AuthServers(),
			Agents:               agents,
		},
		Sessions:    sessions,
		Checkpoints: checkpoints,
		Leading:     leading,
		Machines:    server.Machines{Listen: s.MachineListen, CA: machineCA, Nodes: nodes},
		Metrics:     s.MetricsListen,
		Version:     version,
		Logger:      log,
	})
	if err != nil {
		log.ErrorContext(ctx, "server failed", "err", err)
		return 1
	}
	return 0
}

// signInConfig is people's sign-in as the cluster settings s configure it.
// Its login key is derived from the master key, so every broker of the
// cluster finishes the sign-ins that another started.
func signInConfig(s config.Settings) (oidc.Config, error) {
	master, err := sealing.LoadMasterKey(s.MasterKeyFile)
	if err != nil {
		return oidc.Config{}, fmt.Errorf("open the key for sign-in: %w", err)
	}
	return oidc.Config{
		Issuer:       s.OIDCIssuer,
		ClientID:     s.OIDCClientID,
		ClientSecret: s.OIDCClientSecret.Reveal(),
		PublicURL:    s.PublicURL,
		GroupsScope:  s.OIDCGroupsScope,
		LoginKey:     master.Derive("sign-in under way"),
	}, nil
}

// openClusterSessions opens what agents' sessions need in cluster mode, as
// the settings s name them: the keyring that seals blockers, the key that
// signs answers, and the event log in Postgres, connected as the app role,
// in a schema that `dispatchyard migrate` set up. It also opens people's
// sign-in sessions in the same schema, so every broker of the cluster
// shares them and a restart keeps them. closeSessions closes both. The key
// that signs answers, and the database password when postgres_dsn holds
// none, come from vault when it is not nil.
func openClusterSessions(ctx context.Context, s config.Settings, vault *brokerVault) (_ server.AgentSessions, people oidc.Store, closeSessions func(), _ error) {
	keys, err := openClusterKeys(s)
	if err != nil {
		return server.AgentSessions{}, nil, nil, fmt.Errorf("open the keys that seal blockers: %w", err)
	}
	// The key must exist: every broker of the cluster signs with the one
	// key clients trust, so a broker never makes its own.
	signer, err := answerSigner(ctx, s, vault)
	if err != nil {
		return server.AgentSessions{}, nil, nil, fmt.Errorf("open the key that signs answers: %w", err)
	}
	cfg, err := pgxpool.ParseConfig(s.PostgresDSN)
	if err != nil {
		// pgx's parse errors may quote the DSN, password and all.
		return server.AgentSessions{}, nil, nil, errors.New("open the event log: postgres_dsn is not a Postgres connection string")
	}
	if cfg.ConnConfig.Password == "" && vault != nil {
		if cfg.ConnConfig.Password, err = vault.secret(ctx, "postgres_password"); err != nil {
			return server.AgentSessions{}, nil, nil, fmt.Errorf("open the event log: %w", err)
		}
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return server.AgentSessions{}, nil, nil, fmt.Errorf("open the event log: %w", err)
	}
	store, err := postgres.New(ctx, pool, s.PostgresSchema)
	if err != nil {
		pool.Close()
		return server.AgentSessions{}, nil, nil, fmt.Errorf("open the event log: %w; run dispatchyard migrate "+
			"as the owner role to set up the schema, and connect as the app role", err)
	}
	people, err = postgres.NewSessionStore(ctx, pool, s.PostgresSchema, nil)
	if err != nil {
		store.Close()
		pool.Close()
		return server.AgentSessions{}, nil, nil, fmt.Errorf("open people's sessions: %w", err)
	}
	sessions := server.AgentSessions{Store: store, Keys: keys, Signer: signer}
	if vault != nil {
		// With no address, steps get their own keys: the vault still revokes
		// each one once its lease is released.
		sessions.Vault, sessions.VaultAddress = vault, s.VaultAddress
	}
	return sessions, people, func() {
		store.Close()
		pool.Close()
	}, nil
}

// openClusterKeys returns the keyring of cluster mode: the master key from
// master_key_file, which must exist, readable by its owner only, since a
// new one would leave every sealed field unreadable; and the customers'
// wrapped keys in keys_dir, made for its owner only when missing. The keys
// are files: two or more brokers share them on a volume they all mount,
// where a key is made once by whichever broker links it in first.
func openClusterKeys(s config.Settings) (*sealing.Keyring, error) {
	master, err := sealing.LoadMasterKey(s.MasterKeyFile)
	if err != nil {
		return nil, err
	}
	store, err := sealing.OpenFileKeyStore(s.KeysDir)
	if err != nil {
		return nil, err
	}
	return sealing.NewKeyring(master, store), nil
}

// clusterLeading elects the cluster's leader through the leases of the
// sessions' Postgres store, naming this broker by its host and a random
// suffix, so two brokers on one host differ too.
func clusterLeading(sessions server.AgentSessions) (server.Leading, error) {
	leases, ok := sessions.Store.(leader.Leases)
	if !ok {
		return server.Leading{}, errors.New("the cluster's store keeps no leader lease")
	}
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "broker"
	}
	return server.Leading{Leases: leases, Holder: host + "-" + rand.Text()[:10]}, nil
}
