package openbao

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	vaultv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/vault/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
)

// The plugin's name, kind and version, as its manifest gives them.
const (
	Name    = "openbao"
	Kind    = "vault"
	Version = "0.1.0"
)

// Unwrapping bounds: the default and the most a lease may ask for.
const (
	DefaultUnwrapWithin = 5 * time.Minute
	MaxUnwrapWithin     = time.Hour
)

var (
	namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]{0,62}$`)
	pathPattern = regexp.MustCompile(`^[A-Za-z0-9_.-]+(/[A-Za-z0-9_.-]+)*$`)
)

// Vault serves the Plugin and Vault services for one OpenBao.
type Vault struct {
	pluginv1.UnimplementedPluginServer
	vaultv1.UnimplementedVaultServer

	clock func() time.Time
	mu    sync.Mutex
	cfg   *config
}

// config is what the admin granted.
type config struct {
	bao *client
	// accounts gives each model account the path of the OpenBao engine
	// that makes its keys, such as "openai/creds/step". An account named
	// CUSTOMER/ACCOUNT is that customer's alone.
	accounts map[string]string
	// mount and prefix are where the broker's secrets are, in a key/value
	// store of version 2: <mount>/data/<prefix>/<name>, field "value".
	mount, prefix string
	// throughBroker says that the broker may ask for keys. The admin of the
	// plugin grants it, not the broker.
	throughBroker bool
}

// New returns a vault that serves once it is configured.
func New() *Vault { return &Vault{clock: time.Now} }

// Describe says which plugin this is.
func (*Vault) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{Name: Name, Kind: Kind, Version: Version}, nil
}

// Configure takes the grants: address, token, accounts (a JSON object of
// account, or customer/account, to engine path), secrets (the key/value store's mount and
// prefix, such as "secret/dispatchyard") and keys_through_broker (yes, or
// no when it is not granted).
func (v *Vault) Configure(_ context.Context, r *pluginv1.ConfigureRequest) (*pluginv1.ConfigureResponse, error) {
	g := map[string]string{}
	for _, gr := range r.GetGrants() {
		g[gr.GetNeed()] = gr.GetValue()
	}
	cfg, err := configure(g)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	v.mu.Lock()
	v.cfg = cfg
	v.mu.Unlock()
	return &pluginv1.ConfigureResponse{}, nil
}

func configure(g map[string]string) (*config, error) {
	bao, err := newClient(g["address"], g["token"])
	if err != nil {
		return nil, err
	}
	var accounts map[string]string
	if err := json.Unmarshal([]byte(g["accounts"]), &accounts); err != nil {
		return nil, errors.New("openbao: accounts is not a JSON object of account to engine path")
	}
	for a, p := range accounts {
		_, name, ok := plugins.GrantName(a)
		if !ok || !namePattern.MatchString(name) || !enginePath(p) {
			return nil, fmt.Errorf("openbao: account %q: a name of lower-case letters, digits, _ and -, "+
				"after its customer and a slash if it is one customer's, "+
				"and an engine path such as openai/creds/step", a)
		}
	}
	mount, prefix, ok := strings.Cut(g["secrets"], "/")
	if !ok || !pathPattern.MatchString(g["secrets"]) || strings.Contains(g["secrets"], "..") {
		return nil, errors.New(`openbao: secrets is not a mount and prefix such as "secret/dispatchyard"`)
	}
	through := g["keys_through_broker"]
	if through != "" && through != "yes" && through != "no" {
		return nil, fmt.Errorf("openbao: keys_through_broker is %q, not yes or no", through)
	}
	return &config{bao: bao, accounts: accounts, mount: mount, prefix: prefix, throughBroker: through == "yes"}, nil
}

// enginePath accepts a path to read keys from, never one of OpenBao's own.
func enginePath(p string) bool {
	return pathPattern.MatchString(p) && !strings.Contains(p, "..") &&
		!strings.HasPrefix(p, "sys/") && !strings.HasPrefix(p, "auth/") && !strings.HasPrefix(p, "identity/")
}

// issued reports whether id is the id of a key from one of the
// accounts' engines, so that RevokeKey revokes nothing else.
func (c *config) issued(id string) bool {
	if !pathPattern.MatchString(id) || strings.Contains(id, "..") {
		return false
	}
	for _, p := range c.accounts {
		if strings.HasPrefix(id, p+"/") {
			return true
		}
	}
	return false
}

func (v *Vault) config() (*config, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.cfg == nil {
		return nil, status.Error(codes.FailedPrecondition, "openbao: not configured")
	}
	return v.cfg, nil
}

// IssueKey reads a new key for the account from its engine and wraps it.
// The key passes through this process only; what leaves it is the wrap,
// which the broker could trade as well as the step it is for: so it is
// refused unless keys_through_broker was granted.
func (v *Vault) IssueKey(ctx context.Context, r *vaultv1.IssueKeyRequest) (*vaultv1.IssueKeyResponse, error) {
	cfg, err := v.config()
	if err != nil {
		return nil, err
	}
	if !cfg.throughBroker {
		return nil, status.Error(codes.PermissionDenied, "openbao: this vault gives the broker no keys: "+
			"run the step with dispatchyard exec --vault, which gets its own")
	}
	path, ok := plugins.GrantFor(cfg.accounts, r.GetCustomer(), r.GetAccount())
	if !ok {
		return nil, status.Errorf(codes.NotFound, "openbao: no engine for customer %q's model account %q", r.GetCustomer(), r.GetAccount())
	}
	within := time.Duration(r.GetUnwrapWithinSeconds()) * time.Second
	switch {
	case within == 0:
		within = DefaultUnwrapWithin
	case within > MaxUnwrapWithin:
		return nil, status.Errorf(codes.InvalidArgument, "openbao: unwrap within at most %v", MaxUnwrapWithin)
	}
	var key struct {
		LeaseID       string          `json:"lease_id"`
		LeaseDuration int64           `json:"lease_duration"`
		Data          json.RawMessage `json:"data"`
	}
	if err := cfg.bao.do(ctx, "GET", path, "", nil, &key); err != nil {
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	if key.LeaseID == "" || key.LeaseDuration <= 0 {
		return nil, status.Errorf(codes.FailedPrecondition,
			"openbao: %s gave a key that does not expire; a model account needs an engine whose keys do", path)
	}
	var wrapped struct {
		WrapInfo struct {
			Token string `json:"token"`
		} `json:"wrap_info"`
	}
	err = cfg.bao.do(ctx, "POST", "sys/wrapping/wrap", fmt.Sprintf("%ds", int(within.Seconds())), key.Data, &wrapped)
	clear(key.Data)
	if err != nil || wrapped.WrapInfo.Token == "" {
		if err == nil {
			err = errors.New("OpenBao answered with no wrapped token")
		}
		// The key is no use unwrapped: revoke it at once. If that fails
		// too, its id, which is not a secret, says what to revoke.
		if rerr := revoke(context.WithoutCancel(ctx), cfg, key.LeaseID); rerr != nil {
			return nil, status.Errorf(codes.Unavailable,
				"openbao: wrap the key: %v; revoking key %s failed too, so it lives until it expires: %v", err, key.LeaseID, rerr)
		}
		return nil, status.Errorf(codes.Unavailable, "openbao: wrap the key: %v; the key was revoked", err)
	}
	return &vaultv1.IssueKeyResponse{
		Wrapped:   wrapped.WrapInfo.Token,
		KeyId:     key.LeaseID,
		ExpiresAt: timestamppb.New(v.clock().Add(time.Duration(key.LeaseDuration) * time.Second)),
	}, nil
}

// RevokeKey revokes a key the vault issued.
func (v *Vault) RevokeKey(ctx context.Context, r *vaultv1.RevokeKeyRequest) (*vaultv1.RevokeKeyResponse, error) {
	cfg, err := v.config()
	if err != nil {
		return nil, err
	}
	if !cfg.issued(r.GetKeyId()) {
		return nil, status.Error(codes.InvalidArgument, "openbao: not a key id this vault issues")
	}
	if a := r.GetAccount(); a != "" {
		path, ok := plugins.GrantFor(cfg.accounts, r.GetCustomer(), a)
		if !ok || !strings.HasPrefix(r.GetKeyId(), path+"/") {
			return nil, status.Errorf(codes.InvalidArgument, "openbao: not a key of customer %q's model account %q", r.GetCustomer(), a)
		}
	}
	if err := revoke(ctx, cfg, r.GetKeyId()); err != nil {
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	return &vaultv1.RevokeKeyResponse{}, nil
}

// revoke revokes the key with id keyID, by the key's own path under
// sys/leases/revoke, so the plugin's token needs that right for its
// engines' keys only.
func revoke(ctx context.Context, cfg *config, keyID string) error {
	return cfg.bao.do(ctx, "PUT", "sys/leases/revoke/"+keyID, "", nil, nil)
}

// ReadSecret reads field "value" of the broker's secret name.
func (v *Vault) ReadSecret(ctx context.Context, r *vaultv1.ReadSecretRequest) (*vaultv1.ReadSecretResponse, error) {
	cfg, err := v.config()
	if err != nil {
		return nil, err
	}
	if !namePattern.MatchString(r.GetName()) {
		return nil, status.Error(codes.InvalidArgument, "openbao: a secret's name is lower-case letters, digits, _ and -")
	}
	var s struct {
		Data struct {
			Data map[string]any `json:"data"`
		} `json:"data"`
	}
	if err := cfg.bao.do(ctx, "GET", cfg.mount+"/data/"+cfg.prefix+"/"+r.GetName(), "", nil, &s); err != nil {
		return nil, status.Error(codes.Unavailable, err.Error())
	}
	value, ok := s.Data.Data["value"].(string)
	if !ok {
		return nil, status.Errorf(codes.NotFound, "openbao: secret %q has no text field value", r.GetName())
	}
	return &vaultv1.ReadSecretResponse{Value: value}, nil
}
