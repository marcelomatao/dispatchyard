package agent

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/config"
)

// Identity is a checked agent, as handlers behind a Guard see it. It holds
// no token, so nothing downstream can log, keep or pass one on.
type Identity struct {
	// Agent is the registered agent's name; Owner and Customer are the
	// person and customer it belongs to.
	Agent, Owner, Customer string
	// Issuer is the authorization server that issued the token, ClientID
	// the OAuth client it was issued to, and Subject its sub claim.
	Issuer, ClientID, Subject string
	// Scopes are the token's scopes.
	Scopes []string
	// Expiry is when the token expires, and IssuedAt when it was issued,
	// as its iat claim says; zero when the token has no iat.
	Expiry, IssuedAt time.Time
}

type identityKey struct{}

// FromContext returns the Identity a Guard put in ctx, if any.
func FromContext(ctx context.Context) (Identity, bool) {
	id, ok := ctx.Value(identityKey{}).(Identity)
	return id, ok
}

// Config is what a Guard checks tokens against.
type Config struct {
	// Resource is the broker's canonical MCP URL, which tokens must name in
	// their audience.
	Resource string
	// AuthorizationServers are the issuer URLs of the authorization servers
	// whose tokens are accepted.
	AuthorizationServers []string
	// Agents are the registered agents.
	Agents []config.Agent
	// HTTPClient fetches the servers' metadata and keys. Nil means a new
	// client. It is copied, and the copy given a timeout and https-only
	// redirects.
	HTTPClient *http.Client
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// Logger records refusals; nil means slog.Default(). Tokens are never
	// logged.
	Logger *slog.Logger
}

// Guard admits requests that carry a valid access token of a registered
// agent, and publishes the protected resource metadata that tells agents
// where to get one.
type Guard struct {
	meta   *Metadata
	v      *verifier
	agents map[[2]string]config.Agent
	scopes []string
	log    *slog.Logger
}

// New returns a Guard for cfg.
func New(cfg Config) (*Guard, error) {
	scopes := []string{ScopeAgent}
	meta, err := NewMetadata(cfg.Resource, cfg.AuthorizationServers, scopes)
	if err != nil {
		return nil, err
	}
	if len(cfg.Agents) == 0 {
		return nil, errors.New("agent: no registered agents")
	}
	agents := make(map[[2]string]config.Agent, len(cfg.Agents))
	for _, a := range cfg.Agents {
		if !slices.Contains(cfg.AuthorizationServers, a.Issuer) {
			return nil, fmt.Errorf("agent: %s: issuer is not one of the authorization servers", a.Name)
		}
		key := [2]string{a.Issuer, a.ClientID}
		if _, dup := agents[key]; dup {
			return nil, fmt.Errorf("agent: %s: client %q is registered twice", a.Name, a.ClientID)
		}
		agents[key] = a
	}
	now, log := cfg.Now, cfg.Logger
	if now == nil {
		now = time.Now
	}
	if log == nil {
		log = slog.Default()
	}
	return &Guard{
		meta:   meta,
		v:      newVerifier(cfg.Resource, cfg.AuthorizationServers, newHTTPClient(cfg.HTTPClient), now),
		agents: agents,
		scopes: scopes,
		log:    log,
	}, nil
}

// Metadata returns the protected resource metadata, to serve at its Path.
func (g *Guard) Metadata() *Metadata { return g.meta }

// Wrap returns a handler that calls next only for a request whose
// Authorization header carries a valid bearer token of a registered agent
// with the scopes the broker needs. next gets the request with the agent's
// Identity in its context and without the Authorization header. A token
// anywhere else, such as the query string, is not looked at.
func (g *Guard) Wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, status := bearer(r.Header.Values("Authorization"))
		switch status {
		case http.StatusUnauthorized:
			g.challenge(w, status, "")
			return
		case http.StatusBadRequest:
			g.challenge(w, status, `error="invalid_request"`)
			return
		}
		tok, err := g.v.verify(r.Context(), raw)
		if err != nil {
			g.log.InfoContext(r.Context(), "agent token refused", "reason", err)
			g.challenge(w, http.StatusUnauthorized,
				`error="invalid_token", error_description="the access token is not valid for this broker"`)
			return
		}
		a, ok := g.agents[[2]string{tok.issuer, tok.clientID}]
		if !ok {
			g.log.WarnContext(r.Context(), "token of an unregistered client refused",
				"issuer", tok.issuer, "client_id", tok.clientID)
			http.Error(w, "this client is not registered as an agent", http.StatusForbidden)
			return
		}
		for _, s := range g.scopes {
			if !slices.Contains(tok.scopes, s) {
				w.Header().Set("WWW-Authenticate", fmt.Sprintf(
					`Bearer error="insufficient_scope", scope=%q, resource_metadata=%q`,
					strings.Join(g.scopes, " "), g.meta.URL()))
				http.Error(w, "insufficient scope", http.StatusForbidden)
				return
			}
		}
		id := Identity{
			Agent: a.Name, Owner: a.Owner, Customer: a.Customer,
			Issuer: tok.issuer, ClientID: tok.clientID, Subject: tok.subject,
			Scopes: slices.Clone(tok.scopes), Expiry: tok.expiry, IssuedAt: tok.issuedAt,
		}
		r = r.Clone(context.WithValue(r.Context(), identityKey{}, id))
		r.Header.Del("Authorization")
		next.ServeHTTP(w, r)
	})
}

// challenge answers with status and a Bearer challenge that points at the
// metadata (RFC 9728 section 5.1) and names the scopes needed (RFC 6750
// section 3), after the error attributes in errAttrs, if any.
func (g *Guard) challenge(w http.ResponseWriter, status int, errAttrs string) {
	attrs := fmt.Sprintf(`resource_metadata=%q, scope=%q`, g.meta.URL(), strings.Join(g.scopes, " "))
	if errAttrs != "" {
		attrs = errAttrs + ", " + attrs
	}
	w.Header().Set("WWW-Authenticate", "Bearer "+attrs)
	http.Error(w, http.StatusText(status), status)
}

// bearer returns the token in the Authorization header values, or the
// status to answer with: 401 when there is no bearer token (RFC 6750
// section 3.1 gives no error then), 400 when the header is malformed.
func bearer(values []string) (string, int) {
	switch len(values) {
	case 0:
		return "", http.StatusUnauthorized
	case 1:
	default:
		return "", http.StatusBadRequest
	}
	scheme, token, _ := strings.Cut(values[0], " ")
	if !strings.EqualFold(scheme, "Bearer") {
		return "", http.StatusUnauthorized
	}
	if token == "" || strings.ContainsAny(token, " \t") {
		return "", http.StatusBadRequest
	}
	return token, http.StatusOK
}
