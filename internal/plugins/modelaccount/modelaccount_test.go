package modelaccount

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	modelaccountv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/modelaccount/v1"
	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
	"github.com/marcelomatao/dispatchyard/internal/plugins/modelaccount/fakes"
	"github.com/marcelomatao/dispatchyard/internal/resource"
)

var now = time.Date(2026, 12, 26, 9, 30, 0, 0, time.UTC)

const schema = `{"type":"object","properties":{"ok":{"type":"boolean"}},"required":["ok"],"additionalProperties":false}`

func grants(m map[string]string) *pluginv1.ConfigureRequest {
	r := &pluginv1.ConfigureRequest{}
	for k, v := range m {
		r.Grants = append(r.Grants, &pluginv1.Grant{Need: k, Value: v})
	}
	return r
}

// newPlugin is a plugin configured with the fakes, at a clock the test moves.
func newPlugin(t *testing.T) (*Accounts, *fakes.Services, *time.Time) {
	t.Helper()
	f, at := fakes.New(t), now
	p := New()
	p.clock = func() time.Time { return at }
	if _, err := p.Configure(t.Context(), grants(f.Grants())); err != nil {
		t.Fatal(err)
	}
	return p, f, &at
}

func request(account, model string) *modelaccountv1.CompleteRequest {
	return &modelaccountv1.CompleteRequest{Customer: "acme", Account: account, Model: model, Instructions: "Rules.",
		Input: "Question?", Schema: schema, MaxOutputTokens: 500, Effort: "low"}
}

// Each provider gets the call as its API takes it, with the account's own
// key, and its answer comes back the same way from all three.
func TestCompleteAtEachProvider(t *testing.T) {
	for account, want := range map[string]struct{ provider, model, key, answered string }{
		"claude": {"anthropic", "claude-small", "made-key-1", "claude-small-1"},
		"gpt":    {"openai", "gpt-small", "stored-key", "gpt-small-1"},
		"router": {"openrouter", "acme/small", "stored-key", "acme/small"},
	} {
		t.Run(account, func(t *testing.T) {
			p, f, _ := newPlugin(t)
			out, err := p.Complete(t.Context(), request(account, want.model))
			if err != nil {
				t.Fatal(err)
			}
			if out.GetOutcome() != modelaccountv1.CompleteResponse_OUTCOME_DONE || out.GetText() != `{"ok":true}` ||
				out.GetModel() != want.answered || out.GetInputTokens() != 100 || out.GetCachedInputTokens() != 80 || out.GetOutputTokens() != 7 {
				t.Errorf("Complete = %v", out)
			}
			got := f.Seen()[0]
			if got.Provider != want.provider || got.Key != want.key || got.Model != want.model || got.Instructions != "Rules." ||
				got.Input != "Question?" || got.Effort != "low" || string(got.Schema) != schema {
				t.Errorf("the provider got %+v", got)
			}
			// With no instructions and no effort, neither is sent.
			r := request(account, want.model)
			r.Instructions, r.Effort = "", ""
			if _, err := p.Complete(t.Context(), r); err != nil {
				t.Fatal(err)
			}
			if raw := string(f.Seen()[1].Raw); strings.Contains(raw, "effort") || strings.Contains(raw, "system") {
				t.Errorf("the provider got %s", raw)
			}
		})
	}
}

// OpenRouter is told to use only endpoints of zero data retention, at
// providers that do not train on what they are sent.
func TestOpenRouterKeepsNothing(t *testing.T) {
	p, f, _ := newPlugin(t)
	if _, err := p.Complete(t.Context(), request("router", "acme/small")); err != nil {
		t.Fatal(err)
	}
	var got struct{ Provider map[string]any }
	if err := json.Unmarshal(f.Seen()[0].Raw, &got); err != nil || got.Provider["zdr"] != true || got.Provider["data_collection"] != "deny" {
		t.Errorf("OpenRouter got the provider settings %v, %v", got.Provider, err)
	}
}

// Connections that nothing uses are closed, and one that is in use is
// checked while its answer takes long.
func TestConnectionsAreChecked(t *testing.T) {
	tr, ok := New().http.Transport.(*http.Transport)
	if !ok || tr.IdleConnTimeout <= 0 || tr.HTTP2 == nil || tr.HTTP2.SendPingTimeout <= 0 || tr.HTTP2.PingTimeout <= 0 {
		t.Errorf("the transport is %+v", tr)
	}
}

// An answer that the model declined or did not finish has no text.
func TestCompleteThatDidNotFinish(t *testing.T) {
	const refusedOut, cut = modelaccountv1.CompleteResponse_OUTCOME_REFUSED, modelaccountv1.CompleteResponse_OUTCOME_UNFINISHED
	for _, tc := range []struct {
		account, model, stop string
		want                 modelaccountv1.CompleteResponse_Outcome
	}{
		{"claude", "claude-small", "refusal", refusedOut},
		{"claude", "claude-small", "max_tokens", cut},
		{"claude", "claude-small", "schema_enforcement_failed", cut},
		{"claude", "claude-small", "something_new", cut},
		{"gpt", "gpt-small", "refusal", refusedOut},
		{"gpt", "gpt-small", "incomplete", cut},
		{"router", "acme/small", "content_filter", refusedOut},
		{"router", "acme/small", "length", cut},
	} {
		p, f, _ := newPlugin(t)
		f.Answers(func(fakes.Request) fakes.Answer { return fakes.Answer{Text: `{"ok":tr`, Stop: tc.stop} })
		out, err := p.Complete(t.Context(), request(tc.account, tc.model))
		if err != nil || out.GetOutcome() != tc.want || out.GetText() != "" || out.GetOutputTokens() != 7 {
			t.Errorf("%s, %s: Complete = %v, %v; want %v", tc.account, tc.stop, out, err, tc.want)
		}
	}
}

// What the broker may not ask for never reaches a provider.
func TestCompleteRefuses(t *testing.T) {
	p, f, _ := newPlugin(t)
	for name, tc := range map[string]struct {
		change func(*modelaccountv1.CompleteRequest)
		want   codes.Code
	}{
		"another customer's account": {func(r *modelaccountv1.CompleteRequest) { r.Customer, r.Account = "globex", "theirs" }, codes.NotFound},
		"a customer in the name":     {func(r *modelaccountv1.CompleteRequest) { r.Customer, r.Account = "globex", "acme/theirs" }, codes.NotFound},
		"another account's model":    {func(r *modelaccountv1.CompleteRequest) { r.Model = "claude-small" }, codes.PermissionDenied},
		"no model":                   {func(r *modelaccountv1.CompleteRequest) { r.Model = "" }, codes.PermissionDenied},
		"no input":                   {func(r *modelaccountv1.CompleteRequest) { r.Input = "" }, codes.InvalidArgument},
		"a long input":               {func(r *modelaccountv1.CompleteRequest) { r.Input = strings.Repeat("x", maxText+1) }, codes.InvalidArgument},
		"a schema that is not JSON":  {func(r *modelaccountv1.CompleteRequest) { r.Schema = `{"type"` }, codes.InvalidArgument},
		"a schema of a list":         {func(r *modelaccountv1.CompleteRequest) { r.Schema = `{"type":"array"}` }, codes.InvalidArgument},
		"too many tokens":            {func(r *modelaccountv1.CompleteRequest) { r.MaxOutputTokens = maxOutTokens + 1 }, codes.InvalidArgument},
		"another effort":             {func(r *modelaccountv1.CompleteRequest) { r.Effort = "max" }, codes.InvalidArgument},
	} {
		r := request("gpt", "gpt-small")
		tc.change(r)
		if _, err := p.Complete(t.Context(), r); status.Code(err) != tc.want {
			t.Errorf("%s: %v, want %v", name, err, tc.want)
		}
	}
	if n := len(f.Seen()); n != 0 {
		t.Errorf("%d calls reached a provider", n)
	}
	if out, err := p.Complete(t.Context(), request("theirs", "gpt-small")); err != nil || out.GetText() == "" {
		t.Errorf("the customer's own account: %v, %v", out, err)
	}
	if _, err := New().Complete(t.Context(), request("gpt", "gpt-small")); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("before it is configured: %v", err)
	}
}

// A provider's error has a code the broker can act on, and carries neither
// the key nor what was sent.
func TestCompleteErrors(t *testing.T) {
	for st, want := range map[int]codes.Code{
		http.StatusBadRequest: codes.InvalidArgument, http.StatusTooManyRequests: codes.ResourceExhausted,
		http.StatusPaymentRequired: codes.ResourceExhausted, http.StatusForbidden: codes.PermissionDenied,
		http.StatusRequestTimeout: codes.Unavailable, http.StatusInternalServerError: codes.Unavailable, 529: codes.Unavailable,
		http.StatusFound: codes.Unavailable,
	} {
		p, f, _ := newPlugin(t)
		f.Answers(func(fakes.Request) fakes.Answer {
			return fakes.Answer{Status: st, Header: map[string]string{"Location": f.OpenAI.URL}}
		})
		_, err := p.Complete(t.Context(), request("claude", "claude-small"))
		if status.Code(err) != want || !strings.Contains(err.Error(), "some_error") {
			t.Errorf("%d: %v, want %v and the kind of error", st, err, want)
		}
		if strings.Contains(err.Error(), "SECRET INPUT") || strings.Contains(err.Error(), "made-key") {
			t.Errorf("%d: the error holds what was sent: %v", st, err)
		}
	}
	for name, body := range map[string]string{"not JSON": "<html>", "nothing": "{}", "too long": strings.Repeat(" ", maxAnswer+1)} {
		for account, model := range map[string]string{"claude": "claude-small", "gpt": "gpt-small", "router": "acme/small"} {
			p, f, _ := newPlugin(t)
			f.Answers(func(fakes.Request) fakes.Answer { return fakes.Answer{Body: body} })
			if out, err := p.Complete(t.Context(), request(account, model)); status.Code(err) != codes.Unknown {
				t.Errorf("%s, an answer that is %s: %v, %v", account, name, out, err)
			}
		}
	}
}

// A call whose answer did not come says whether the provider may have made
// it: UNAVAILABLE is only for one that was never sent.
func TestCompleteWithNoAnswer(t *testing.T) {
	p, f, _ := newPlugin(t)
	arrived, hang := make(chan struct{}), make(chan struct{})
	defer close(hang)
	f.Answers(func(fakes.Request) fakes.Answer { arrived <- struct{}{}; <-hang; return fakes.Answer{} })
	for want, end := range map[codes.Code]func(cancel func()){
		codes.Canceled: func(cancel func()) { cancel() },
		codes.Unknown:  func(func()) { f.OpenAI.CloseClientConnections() },
	} {
		ctx, cancel := context.WithCancel(t.Context())
		got := make(chan error)
		go func() { _, err := p.Complete(ctx, request("gpt", "gpt-small")); got <- err }()
		<-arrived
		end(cancel)
		if err := <-got; status.Code(err) != want {
			t.Errorf("%v, want %v", err, want)
		}
		cancel()
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Second)
	defer cancel()
	go func() { <-arrived }()
	if _, err := p.Complete(ctx, request("gpt", "gpt-small")); status.Code(err) != codes.DeadlineExceeded {
		t.Errorf("a call that took too long: %v", err)
	}

	p, f, _ = newPlugin(t)
	f.OpenAI.Close()
	if _, err := p.Complete(t.Context(), request("gpt", "gpt-small")); status.Code(err) != codes.Unavailable {
		t.Errorf("a provider that cannot be reached: %v", err)
	}
	f.Bao.Close()
	if _, err := p.Complete(t.Context(), request("router", "acme/small")); status.Code(err) != codes.Unavailable {
		t.Errorf("a vault that cannot be reached: %v", err)
	}
}

// How long a call may take grows with what it may write.
func TestCallTime(t *testing.T) {
	for tokens, want := range map[uint32]time.Duration{1000: 75 * time.Second, maxOutTokens: 9 * time.Minute} {
		if got := callTime(tokens); got != want {
			t.Errorf("%d tokens may take %v, want %v", tokens, got, want)
		}
	}
}

// Only a key that the provider does not know is read again: a call that it
// refuses for another reason leaves the key as it is.
func TestCompleteRefusedByTheProvider(t *testing.T) {
	const moderation = `{"error":{"code":403,"message":"SECRET INPUT","metadata":{"reasons":["violence"]}}}`
	for name, tc := range map[string]struct{ account, model, body string }{
		"by kind":    {"claude", "claude-small", `{"type":"error","error":{"type":"permission_error","message":"SECRET INPUT"}}`},
		"moderation": {"router", "acme/small", moderation},
	} {
		p, f, _ := newPlugin(t)
		f.Answers(func(fakes.Request) fakes.Answer { return fakes.Answer{Status: http.StatusForbidden, Body: tc.body} })
		for range 2 {
			_, err := p.Complete(t.Context(), request(tc.account, tc.model))
			if status.Code(err) != codes.PermissionDenied || strings.Contains(err.Error(), "SECRET") ||
				name == "by kind" && !strings.Contains(err.Error(), "permission_error") {
				t.Errorf("%s: %v", name, err)
			}
		}
		if issued, revoked := f.Keys(); len(issued) > 1 || len(revoked) != 0 {
			t.Errorf("%s: made the keys %v and ended %v", name, issued, revoked)
		}
	}
}

// An account that reached the spending limit its owner set at Anthropic has
// no quota left, though the status is that of a bad request.
func TestCompleteOverTheSpendingLimit(t *testing.T) {
	for message, want := range map[string]codes.Code{
		"You have reached your specified API usage limits. You will regain access on 2027-01-01 at 00:00 UTC.":           codes.ResourceExhausted,
		"You have reached your specified workspace API usage limits. You will regain access on 2027-01-01 at 00:00 UTC.": codes.ResourceExhausted,
		"messages.0: You have reached your specified end":                                                                codes.InvalidArgument,
	} {
		p, f, _ := newPlugin(t)
		f.Answers(func(fakes.Request) fakes.Answer {
			return fakes.Answer{Status: http.StatusBadRequest, Body: `{"type":"error","error":{"type":"invalid_request_error","message":"` + message + `"}}`}
		})
		_, err := p.Complete(t.Context(), request("claude", "claude-small"))
		if status.Code(err) != want || !strings.Contains(err.Error(), "invalid_request_error") || strings.Contains(err.Error(), "You have") {
			t.Errorf("%s: %v, want %v", message, err, want)
		}
	}
}

// A key an engine makes is used while it holds and ended after; a stored
// one is read again after a while, and at once when a provider refuses it.
func TestKeysAreRenewed(t *testing.T) {
	p, f, at := newPlugin(t)
	call := func(account, model string) (string, error) {
		_, err := p.Complete(t.Context(), request(account, model))
		seen := f.Seen()
		if err != nil {
			return "", err
		}
		return seen[len(seen)-1].Key, nil
	}
	check := func(account, model, want string) {
		t.Helper()
		if got, err := call(account, model); err != nil || got != want {
			t.Errorf("%s was called with %q, %v; want %q", account, got, err, want)
		}
	}
	check("claude", "claude-small", "made-key-1")
	*at = at.Add(8 * time.Minute)
	check("claude", "claude-large", "made-key-1")
	*at = at.Add(30 * time.Second) // 90 seconds of its ten minutes are left, and the call may take 67.5
	check("claude", "claude-small", "made-key-2")
	if _, revoked := f.Keys(); !slices.Equal(revoked, []string{"made-key-1"}) {
		t.Errorf("ended %v", revoked)
	}

	check("gpt", "gpt-small", "stored-key")
	f.Store("new-key")
	if _, err := call("gpt", "gpt-small"); status.Code(err) != codes.FailedPrecondition {
		t.Errorf("a key that no longer works: %v", err)
	}
	check("gpt", "gpt-small", "new-key")
	p.Close(t.Context())
	if issued, revoked := f.Keys(); len(issued) != 2 || !slices.Equal(issued, revoked) {
		t.Errorf("made %v and ended %v", issued, revoked)
	}
}

// The quotas a provider gives with an answer, or when asked, are listed, and
// one that has reset since is all there again.
func TestListAccounts(t *testing.T) {
	p, f, at := newPlugin(t)
	list := func() map[string][]string {
		t.Helper()
		out, err := p.ListAccounts(t.Context(), &modelaccountv1.ListAccountsRequest{})
		if err != nil {
			t.Fatal(err)
		}
		got := map[string][]string{}
		for _, a := range out.GetAccounts() {
			id := a.GetCustomer() + "/" + a.GetName() + " " + a.GetProvider()
			got[id] = []string{}
			for _, q := range a.GetQuotas() {
				b, _ := json.Marshal([]any{q.GetName(), q.GetLimit(), q.GetUsed(), q.GetResetsAt().AsTime().Format(time.RFC3339)})
				got[id] = append(got[id], string(b))
			}
		}
		return got
	}
	want := func(id string, quotas ...string) {
		t.Helper()
		if got, ok := list()[id]; !ok || !slices.Equal(got, quotas) {
			t.Errorf("%s has %v, want %v", id, got, quotas)
		}
	}
	want("/claude anthropic")
	want("acme/theirs openai")
	want("/router openrouter", `["spend-cents",2000,450,"2027-01-01T00:00:00Z"]`)

	f.Answers(func(r fakes.Request) fakes.Answer {
		if r.Provider == "anthropic" {
			return fakes.Answer{Status: http.StatusTooManyRequests, Header: map[string]string{
				"anthropic-ratelimit-requests-limit": "50", "anthropic-ratelimit-requests-remaining": "0", "anthropic-ratelimit-requests-reset": "2026-12-26T09:31:00Z",
				"anthropic-ratelimit-tokens-limit": "1000", "anthropic-ratelimit-tokens-remaining": "many", "anthropic-ratelimit-tokens-reset": "2026-12-26T09:31:00Z",
			}}
		}
		return fakes.Answer{Text: "{}", Header: map[string]string{
			"x-ratelimit-limit-requests": "60", "x-ratelimit-remaining-requests": "59", "x-ratelimit-reset-requests": "1s",
			"x-ratelimit-limit-tokens": "150000", "x-ratelimit-remaining-tokens": "149984", "x-ratelimit-reset-tokens": "6m0s",
		}}
	})
	_, _ = p.Complete(t.Context(), request("claude", "claude-small"))
	_, _ = p.Complete(t.Context(), request("gpt", "gpt-small"))
	want("/claude anthropic", `["claude-small requests",50,50,"2026-12-26T09:31:00Z"]`)
	want("/gpt openai", `["gpt-small requests",60,1,"2026-12-26T09:30:01Z"]`, `["gpt-small tokens",150000,16,"2026-12-26T09:36:00Z"]`)
	*at = at.Add(2 * time.Minute)
	want("/claude anthropic", `["claude-small requests",50,0,"2026-12-26T09:31:00Z"]`)

	f.OpenRouter.Close() // a provider that does not answer changes nothing
	want("/router openrouter", `["spend-cents",2000,450,"2027-01-01T00:00:00Z"]`)
}

// The quotas of each model an account may call are its own, whatever the
// other models' are, and the broker takes them all.
func TestQuotasAreOfOneModel(t *testing.T) {
	p, f, _ := newPlugin(t)
	limit := map[string]string{"claude-small": "50", "claude-large": "5"}
	f.Answers(func(r fakes.Request) fakes.Answer {
		return fakes.Answer{Text: "{}", Header: map[string]string{"anthropic-ratelimit-requests-limit": limit[r.Model],
			"anthropic-ratelimit-requests-remaining": "0", "anthropic-ratelimit-requests-reset": "2026-12-26T09:31:00Z"}}
	})
	for model := range limit {
		if _, err := p.Complete(t.Context(), request("claude", model)); err != nil {
			t.Fatal(err)
		}
	}
	got, _ := p.accounts["claude"].known(now)
	if len(got) != 2 || got[0].name != "claude-large requests" || got[0].limit != 5 || got[1].name != "claude-small requests" || got[1].limit != 50 {
		t.Errorf("the account has %+v", got)
	}

	a, long := &account{}, strings.Repeat("m", 125)
	for i := range maxModels {
		var qs []quota
		for _, name := range []string{"requests", "tokens", "input-tokens", "output-tokens"} {
			qs = append(qs, quota{name: name, limit: 1, resetsAt: now.Add(time.Minute)})
		}
		a.learn(ofModel(fmt.Sprintf("%s-%02d", long, i), qs))
	}
	r := resource.Account{Name: "a", Provider: "anthropic"}
	quotas, _ := a.known(now)
	for _, q := range quotas {
		r.Quotas = append(r.Quotas, resource.Quota{Name: q.name, Limit: q.limit, ResetsAt: q.resetsAt})
	}
	if _, err := resource.AccountReported("acme", "plugin", r, now); err != nil || len(quotas) != 4*maxModels {
		t.Errorf("%d quotas of %d models: %v", len(quotas), maxModels, err)
	}
}

// An account whose provider sets it no limit any more has none of the quotas
// known before, and says so. One whose provider said nothing yet does not.
func TestListAccountsWithNoLimit(t *testing.T) {
	p, f, _ := newPlugin(t)
	router := func() (quotas int, noLimit bool) {
		t.Helper()
		out, err := p.ListAccounts(t.Context(), &modelaccountv1.ListAccountsRequest{})
		if err != nil {
			t.Fatal(err)
		}
		for _, a := range out.GetAccounts() {
			if a.GetName() == "router" {
				quotas, noLimit = len(a.GetQuotas()), a.GetNoLimit()
			} else if a.GetNoLimit() {
				t.Errorf("%s has no limit", a.GetName())
			}
		}
		return quotas, noLimit
	}
	for _, tc := range []struct {
		limit   string
		quotas  int
		noLimit bool
	}{
		{`"limit":5,"limit_remaining":0,"limit_reset":null`, 1, false},
		{`"limit":null,"limit_remaining":null,"limit_reset":null`, 0, true},
		{`"other":1`, 0, true}, // it says nothing of a limit, which changes nothing
		{`"limit":5,"limit_remaining":5,"limit_reset":null`, 1, false},
		{`"other":1`, 1, false},
	} {
		f.Limit(tc.limit)
		if quotas, noLimit := router(); quotas != tc.quotas || noLimit != tc.noLimit {
			t.Errorf("with %s: %d quotas, no limit %v", tc.limit, quotas, noLimit)
		}
	}
}

// Only an account that its grant gives to agents too is listed as theirs.
func TestListAccountsSaysWhichAreForAgents(t *testing.T) {
	g := fakes.New(t).Grants()
	var accounts map[string]map[string]any
	if err := json.Unmarshal([]byte(g["accounts"]), &accounts); err != nil {
		t.Fatal(err)
	}
	accounts["gpt"]["agents"] = true
	b, err := json.Marshal(accounts)
	if err != nil {
		t.Fatal(err)
	}
	g["accounts"] = string(b)
	p := New()
	if _, err := p.Configure(t.Context(), grants(g)); err != nil {
		t.Fatal(err)
	}
	out, err := p.ListAccounts(t.Context(), &modelaccountv1.ListAccountsRequest{})
	if err != nil || len(out.GetAccounts()) != 4 {
		t.Fatalf("ListAccounts = %v, %v", out, err)
	}
	for _, a := range out.GetAccounts() {
		if a.GetAgents() != (a.GetName() == "gpt") {
			t.Errorf("%s is listed for agents: %v", a.GetName(), a.GetAgents())
		}
	}
}

func TestNextReset(t *testing.T) {
	day := func(s string) time.Time {
		d, err := time.Parse("2006-01-02T15:04", s)
		if err != nil {
			t.Fatal(err)
		}
		return d
	}
	for _, tc := range []struct {
		every     string
		now, want time.Time
	}{
		{"daily", day("2026-12-31T23:59"), day("2027-01-01T00:00")},
		{"weekly", day("2026-12-26T09:30"), day("2026-12-28T00:00")}, // a Saturday
		{"weekly", day("2026-12-27T09:30"), day("2026-12-28T00:00")}, // a Sunday
		{"weekly", day("2026-12-28T00:00"), day("2027-01-04T00:00")}, // a Monday
		{"monthly", day("2026-01-31T09:30"), day("2026-02-01T00:00")},
		{"", now, never},
	} {
		if got := nextReset(tc.every, tc.now); !got.Equal(tc.want) {
			t.Errorf("%s from %v = %v, want %v", tc.every, tc.now, got, tc.want)
		}
	}
	for json, want := range map[string]int{
		`{"data":{"limit":null,"limit_remaining":null}}`:               0,
		`{"data":{"limit":5,"limit_remaining":-1,"limit_reset":null}}`: 1,
	} {
		if qs, err := (openRouter{}).readQuotas([]byte(json), now); err != nil || len(qs) != want || want == 1 && qs[0].used != 500 {
			t.Errorf("%s: %+v, %v", json, qs, err)
		}
	}
	for _, json := range []string{`{}`, `{"data":{"limit":5}}`, `{"data":{"limit":"5","limit_remaining":5}}`} {
		if qs, err := (openRouter{}).readQuotas([]byte(json), now); err == nil {
			t.Errorf("%s: %+v", json, qs)
		}
	}
}

func TestConfigureRefuses(t *testing.T) {
	good := `{"provider":"openai","key":"secret/data/models/x","models":["gpt"]}`
	for name, accounts := range map[string]string{
		"nothing": "", "no account": "{}", "a list": "[]", "an unknown field": `{"a":{"provider":"openai","key":"secret/data/x","models":["m"],"secret":"x"}}`,
		"a bad name": `{"A b":` + good + `}`, "a name in a name": `{"a/b/c":` + good + `}`,
		"another provider":  `{"a":{"provider":"other","key":"secret/data/x","models":["m"]}}`,
		"no model":          `{"a":{"provider":"openai","key":"secret/data/x"}}`,
		"OpenBao's own key": `{"a":{"provider":"openai","key":"sys/raw/x","models":["m"]}}`,
		"plain http":        `{"a":{"provider":"openai","key":"secret/data/x","models":["m"],"address":"http://proxy.example.com"}}`,
		"a query":           `{"a":{"provider":"openai","key":"secret/data/x","models":["m"],"address":"https://proxy.example.com?x=1"}}`,
	} {
		if _, err := New().Configure(t.Context(), grants(map[string]string{"accounts": accounts, "vault": "https://bao.example.com", "token": "t"})); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: %v", name, err)
		}
	}
	ok := map[string]string{"accounts": `{"a":` + good + `}`, "vault": "https://bao.example.com", "token": "t"}
	if _, err := New().Configure(t.Context(), grants(ok)); err != nil {
		t.Errorf("a good grant: %v", err)
	}
	ok["vault"] = "http://bao.example.com"
	if _, err := New().Configure(t.Context(), grants(ok)); status.Code(err) != codes.InvalidArgument {
		t.Errorf("a vault over plain http: %v", err)
	}
}

// The manifest is one the host accepts, and names what Describe says.
func TestManifest(t *testing.T) {
	m, err := plugins.ParseManifest(Manifest)
	if err != nil {
		t.Fatal(err)
	}
	needs := map[string]string{}
	for _, n := range m.Needs {
		needs[n.Name] = n.Kind
	}
	if m.Name != Name || m.Kind != Kind || m.Version != Version || len(needs) != 4 || needs["accounts"] != "setting" ||
		needs["vault"] != "setting" || needs["token"] != "secret" || needs["servers"] != "network" {
		t.Errorf("the manifest is %+v", m)
	}
}
