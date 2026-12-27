// Package modelaccount is the model-account plugin: it calls models at
// Anthropic, OpenAI and OpenRouter for the broker, each account with a key
// that the plugin gets from OpenBao itself, and says how much of each
// account's quotas is left. The broker never sees a key, and can call only
// the models an admin listed for an account.
package modelaccount

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptrace"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	modelaccountv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/modelaccount/v1"
	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/openbao"
)

// The plugin's name, kind and version, as its manifest gives them.
const (
	Name    = "model-accounts"
	Kind    = "model_account"
	Version = "0.1.0"
)

const (
	askTimeout   = 15 * time.Second
	callTimeout  = time.Minute           // of one call, and for each token it may write
	tokenTimeout = 15 * time.Millisecond // so at most nine minutes, with maxOutTokens
	maxText      = 1 << 20               // bytes of instructions, input or schema
	maxAnswer    = 4 << 20               // bytes read of one answer
	maxOutTokens = 32000
)

// Accounts serves the Plugin and ModelAccount services.
type Accounts struct {
	pluginv1.UnimplementedPluginServer
	modelaccountv1.UnimplementedModelAccountServer

	clock func() time.Time
	http  *http.Client

	mu       sync.Mutex
	accounts map[string]*account
}

// New returns an Accounts that serves once it is configured.
func New() *Accounts {
	return &Accounts{clock: time.Now, http: &http.Client{
		Transport: &http.Transport{Proxy: nil, ForceAttemptHTTP2: true, TLSHandshakeTimeout: 10 * time.Second,
			IdleConnTimeout: 90 * time.Second,
			// A connection that is lost while a model thinks is found by a ping.
			HTTP2: &http.HTTP2Config{SendPingTimeout: 30 * time.Second, PingTimeout: 15 * time.Second}},
		// A redirect could carry the key elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}
}

// Describe says which plugin this is.
func (*Accounts) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{Name: Name, Kind: Kind, Version: Version}, nil
}

// Configure takes the grants: accounts, vault and token.
func (p *Accounts) Configure(_ context.Context, r *pluginv1.ConfigureRequest) (*pluginv1.ConfigureResponse, error) {
	g := map[string]string{}
	for _, gr := range r.GetGrants() {
		g[gr.GetNeed()] = gr.GetValue()
	}
	keys, err := openbao.NewKeys(g["vault"], g["token"])
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	accounts, err := parseAccounts(g["accounts"], keys)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	p.mu.Lock()
	p.accounts = accounts
	p.mu.Unlock()
	return &pluginv1.ConfigureResponse{}, nil
}

func (p *Accounts) all() (map[string]*account, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.accounts == nil {
		return nil, status.Error(codes.FailedPrecondition, "modelaccount: not configured")
	}
	return p.accounts, nil
}

// Complete makes one call to one model.
func (p *Accounts) Complete(ctx context.Context, r *modelaccountv1.CompleteRequest) (*modelaccountv1.CompleteResponse, error) {
	all, err := p.all()
	if err != nil {
		return nil, err
	}
	a, ok := plugins.GrantFor(all, r.GetCustomer(), r.GetAccount())
	if !ok {
		return nil, status.Errorf(codes.NotFound, "modelaccount: customer %q has no model account %q", r.GetCustomer(), r.GetAccount())
	}
	if !slices.Contains(a.models, r.GetModel()) {
		return nil, status.Errorf(codes.PermissionDenied, "modelaccount: account %q may not call model %q", r.GetAccount(), r.GetModel())
	}
	c, err := check(r)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "modelaccount: "+err.Error())
	}
	body, err := json.Marshal(a.api.body(c))
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, "modelaccount: the call does not encode")
	}
	b, err := p.do(ctx, a, c.model, http.MethodPost, a.api.path(), body, callTime(r.GetMaxOutputTokens()))
	if err != nil {
		return nil, err
	}
	out, err := a.api.read(b)
	if err != nil {
		return nil, status.Errorf(codes.Unknown, "modelaccount: %s gave an answer that cannot be read: %v", a.provider, err)
	}
	return &modelaccountv1.CompleteResponse{
		Outcome: map[outcome]modelaccountv1.CompleteResponse_Outcome{
			done:       modelaccountv1.CompleteResponse_OUTCOME_DONE,
			refused:    modelaccountv1.CompleteResponse_OUTCOME_REFUSED,
			unfinished: modelaccountv1.CompleteResponse_OUTCOME_UNFINISHED,
		}[out.outcome],
		Text: out.text, Model: out.model, InputTokens: out.input, CachedInputTokens: out.cached, OutputTokens: out.output,
	}, nil
}

// callTime is how long a call that may write tokens may take.
func callTime(tokens uint32) time.Duration {
	return callTimeout + time.Duration(tokens)*tokenTimeout
}

// check returns r as a call, or why it cannot be made.
func check(r *modelaccountv1.CompleteRequest) (call, error) {
	var schema map[string]json.RawMessage
	switch {
	case r.GetInput() == "":
		return call{}, errors.New("there is no input")
	case len(r.GetInput()) > maxText || len(r.GetInstructions()) > maxText || len(r.GetSchema()) > maxText:
		return call{}, fmt.Errorf("the input, the instructions or the schema is over %d bytes", maxText)
	case json.Unmarshal([]byte(r.GetSchema()), &schema) != nil || string(schema["type"]) != `"object"`:
		return call{}, errors.New("the schema is not a JSON Schema of an object")
	case r.GetMaxOutputTokens() < 1 || r.GetMaxOutputTokens() > maxOutTokens:
		return call{}, fmt.Errorf("max_output_tokens is not 1 to %d", maxOutTokens)
	case !slices.Contains([]string{"", "low", "medium", "high"}, r.GetEffort()):
		return call{}, errors.New("effort is not low, medium or high")
	}
	return call{
		model: r.GetModel(), instructions: r.GetInstructions(), input: r.GetInput(), effort: r.GetEffort(),
		schema: json.RawMessage(r.GetSchema()), maxOutputTokens: r.GetMaxOutputTokens(),
	}, nil
}

// do sends one request to a's provider with a's key, learns the quotas of
// model, if it calls one, from the answer, and returns the body of one with status 200. Its errors name
// the provider, the status and the kind of error, never what was sent.
func (p *Accounts) do(ctx context.Context, a *account, model, method, path string, body []byte, within time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, within)
	defer cancel()
	key, err := a.key.get(ctx, p.clock(), within)
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "modelaccount: the key of account %q: %v", a.name, err)
	}
	badKey := false
	defer func() { a.key.done(ctx, key, badKey) }()
	// From when it has a connection, the request may have been sent.
	var sent atomic.Bool
	trace := &httptrace.ClientTrace{GotConn: func(httptrace.GotConnInfo) { sent.Store(true) }}
	// The host is the provider's, or one an admin granted, and the path the
	// plugin's own.
	req, err := http.NewRequestWithContext(httptrace.WithClientTrace(ctx, trace), method, a.base.JoinPath(path).String(), bytes.NewReader(body)) //nolint:gosec // see above
	if err != nil {
		return nil, status.Error(codes.Internal, "modelaccount: the request cannot be made")
	}
	a.api.auth(req.Header, key.Value)
	req.Header.Set("Content-Type", "application/json")
	resp, err := p.http.Do(req) //nolint:gosec // see above
	if err != nil {
		return nil, status.Errorf(lostCode(ctx, sent.Load()), "modelaccount: call %s: %v", a.provider, err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(resp.Body, maxAnswer+1))
	if err != nil {
		return nil, status.Errorf(lostCode(ctx, sent.Load()), "modelaccount: read the answer of %s: %v", a.provider, err)
	}
	if model != "" {
		a.learn(ofModel(model, a.api.quotas(resp.Header, p.clock())))
	}
	if resp.StatusCode == http.StatusOK && len(b) <= maxAnswer {
		return b, nil
	}
	code := codes.InvalidArgument
	switch s := resp.StatusCode; {
	case s == http.StatusOK: // longer than any answer should be
		code = codes.Unknown
	case s == http.StatusUnauthorized:
		badKey = true
		code = codes.FailedPrecondition
	case s == http.StatusForbidden:
		// The key is good: it is the model or what was sent that is refused.
		code = codes.PermissionDenied
	case s == http.StatusTooManyRequests || s == http.StatusPaymentRequired || overSpendLimit(a.api, s, b):
		code = codes.ResourceExhausted
	case s < 400 || s >= 500 || s == http.StatusRequestTimeout || s == http.StatusConflict:
		code = codes.Unavailable
	}
	return nil, status.Errorf(code, "modelaccount: %s answered %d%s", a.provider, resp.StatusCode, errorKind(b))
}

// lostCode is the code of a call whose answer did not come: UNAVAILABLE only
// when the request was surely not sent, or else the provider may have made
// the call and counted it.
func lostCode(ctx context.Context, sent bool) codes.Code {
	switch {
	case !sent:
		return codes.Unavailable
	case ctx.Err() != nil:
		return status.FromContextError(ctx.Err()).Code()
	}
	return codes.Unknown
}

// overSpendLimit reports whether api answered with status and b because the
// account reached a spending limit that its owner set.
func overSpendLimit(api provider, status int, b []byte) bool {
	l, ok := api.(spendLimiter)
	return ok && l.overSpendLimit(status, b)
}

// errorKind is the kind of error a provider's answer names, such as
// " (rate_limit_error)". Its message is left out: it may repeat what was
// sent.
func errorKind(b []byte) string {
	var in struct {
		Error struct {
			Type string `json:"type"`
		} `json:"error"`
	}
	if json.Unmarshal(b, &in) != nil || !namePattern.MatchString(in.Error.Type) {
		return ""
	}
	return " (" + in.Error.Type + ")"
}

// ListAccounts lists the accounts, and asks the providers that say so what
// is left of their quotas. One that does not answer leaves them as they
// were.
func (p *Accounts) ListAccounts(ctx context.Context, _ *modelaccountv1.ListAccountsRequest) (*modelaccountv1.ListAccountsResponse, error) {
	all, err := p.all()
	if err != nil {
		return nil, err
	}
	var wg sync.WaitGroup
	for _, a := range all {
		if q, ok := a.api.(asker); ok {
			wg.Go(func() {
				if b, err := p.do(ctx, a, "", http.MethodGet, q.quotaPath(), nil, askTimeout); err == nil {
					if qs, err := q.readQuotas(b, p.clock()); err == nil {
						a.replace(qs)
					}
				}
			})
		}
	}
	wg.Wait()
	out := &modelaccountv1.ListAccountsResponse{}
	for _, a := range all {
		quotas, noLimit := a.known(p.clock())
		acc := &modelaccountv1.Account{Customer: a.customer, Name: a.name, Provider: a.provider, Models: a.models,
			NoLimit: noLimit, Agents: a.agents}
		for _, q := range quotas {
			acc.Quotas = append(acc.Quotas, &modelaccountv1.Quota{
				Name: q.name, Limit: q.limit, Used: q.used, ResetsAt: timestamppb.New(q.resetsAt)})
		}
		out.Accounts = append(out.Accounts, acc)
	}
	slices.SortFunc(out.Accounts, func(x, y *modelaccountv1.Account) int {
		if x.GetCustomer()+"/"+x.GetName() < y.GetCustomer()+"/"+y.GetName() {
			return -1
		}
		return 1
	})
	return out, nil
}

// Close ends the keys that OpenBao made for the plugin, all at the same time
// and until ctx ends, also those that a call still uses.
func (p *Accounts) Close(ctx context.Context) {
	p.mu.Lock()
	defer p.mu.Unlock()
	var wg sync.WaitGroup
	for _, a := range p.accounts {
		wg.Go(func() { a.key.close(ctx) })
	}
	wg.Wait()
}
