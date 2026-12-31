// Package fakes stands in for the services the model-account plugin calls,
// for its tests and the broker's: an OpenBao with the accounts' keys, and
// the APIs of Anthropic, OpenAI and OpenRouter. Each API checks that a
// request is one the service's documentation describes, and answers with
// what a test told it to.
package fakes

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// Services are the fakes, each on a loopback address of its own.
type Services struct {
	Bao, Anthropic, OpenAI, OpenRouter *httptest.Server

	t  *testing.T
	mu sync.Mutex
	// answer is what the model answers a request with.
	answer func(Request) Answer
	// issued and revoked are the keys the engine made and ended.
	issued, revoked []string
	seen            []Request
	stored          string
	limit           string // what OpenRouter says of its key
}

// Token is the OpenBao token the plugin is granted.
const Token = "s.models"

// Request is what a fake API was asked, whatever its shape.
type Request struct {
	Provider, Key, Model, Instructions, Input, Effort string
	Schema                                            json.RawMessage
	Raw                                               []byte
}

// Answer is what a fake API answers with. The zero Answer is an empty text.
type Answer struct {
	Text string
	// Stop is the provider's own word for how it ended; empty is done.
	Stop string
	// Status is the HTTP status, 200 when zero; any other sends an error.
	Status int
	Header map[string]string
	Body   string // sent as it is, in place of all of the above but Status
}

// New starts the fakes, and stops them when t ends. The model answers
// {"ok":true} until Answer says otherwise.
func New(t *testing.T) *Services {
	s := &Services{t: t, stored: "stored-key", limit: `"limit":20,"limit_remaining":15.5,"limit_reset":"monthly"`, answer: func(Request) Answer { return Answer{Text: `{"ok":true}`} }}
	serve := func(h http.HandlerFunc) *httptest.Server {
		srv := httptest.NewServer(h)
		t.Cleanup(srv.Close)
		return srv
	}
	s.Bao, s.Anthropic = serve(s.bao), serve(s.anthropic)
	s.OpenAI, s.OpenRouter = serve(s.openAI), serve(s.openRouter)
	return s
}

// Answers sets what the model answers a request with.
func (s *Services) Answers(f func(Request) Answer) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.answer = f
}

// Store changes the key in OpenBao's key/value store.
func (s *Services) Store(key string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.stored = key
}

// Limit changes what OpenRouter says of its key's limit: the JSON fields of
// it.
func (s *Services) Limit(fields string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.limit = fields
}

// Seen returns the requests the APIs got.
func (s *Services) Seen() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]Request(nil), s.seen...)
}

// Keys returns the keys the engine made, and those it was told to end.
func (s *Services) Keys() (issued, revoked []string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.issued...), append([]string(nil), s.revoked...)
}

// Grants are what an admin grants the plugin to use these fakes, with three
// accounts of every customer's and one of customer acme's alone: "claude"
// has a key an engine makes for ten minutes, the others the stored one.
func (s *Services) Grants() map[string]string {
	// Where OpenBao has each account's key.
	const (
		engine       = "anthropic/creds/broker"
		atOpenAI     = "secret/data/models/openai"
		atOpenRouter = "secret/data/models/openrouter"
		atAcme       = "secret/data/models/acme"
	)
	accounts := map[string]any{
		"claude":      map[string]any{"provider": "anthropic", "key": engine, "field": "api_key", "models": []string{"claude-small", "claude-large"}, "address": s.Anthropic.URL},
		"gpt":         map[string]any{"provider": "openai", "key": atOpenAI, "models": []string{"gpt-small"}, "address": s.OpenAI.URL},
		"router":      map[string]any{"provider": "openrouter", "key": atOpenRouter, "models": []string{"acme/small"}, "address": s.OpenRouter.URL},
		"acme/theirs": map[string]any{"provider": "openai", "key": atAcme, "models": []string{"gpt-small"}, "address": s.OpenAI.URL},
	}
	b, err := json.Marshal(accounts)
	if err != nil {
		s.t.Fatal(err)
	}
	host := func(srv *httptest.Server) string { return strings.TrimPrefix(srv.URL, "http://") }
	return map[string]string{"accounts": string(b), "vault": s.Bao.URL, "token": Token,
		"servers": strings.Join([]string{host(s.Bao), host(s.Anthropic), host(s.OpenAI), host(s.OpenRouter)}, ",")}
}

func (s *Services) bao(w http.ResponseWriter, r *http.Request) {
	if r.Header.Get("X-Vault-Token") != Token {
		http.Error(w, `{"errors":["permission denied"]}`, http.StatusForbidden)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/v1/anthropic/creds/broker":
		key := fmt.Sprintf("made-key-%d", len(s.issued)+1)
		s.issued = append(s.issued, key)
		_, _ = fmt.Fprintf(w, `{"lease_id":"anthropic/creds/broker/%s","lease_duration":600,"data":{"api_key":%q}}`, key, key)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/secret/data/models/"):
		_, _ = fmt.Fprintf(w, `{"lease_id":"","lease_duration":0,"data":{"data":{"value":%q},"metadata":{"version":1}}}`, s.stored)
	case r.Method == http.MethodPut && strings.HasPrefix(r.URL.Path, "/v1/sys/leases/revoke/"):
		s.revoked = append(s.revoked, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, `{"errors":["no such path"]}`, http.StatusNotFound)
	}
}

// good reports whether key is one that works now.
func (s *Services) good(key string) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	if key == s.stored {
		return true
	}
	made, ended := false, false
	for _, k := range s.issued {
		made = made || k == key
	}
	for _, k := range s.revoked {
		ended = ended || k == key
	}
	return made && !ended
}

// ask records r and returns the test's answer, or an error answer already
// sent as nil.
func (s *Services) ask(w http.ResponseWriter, r Request) *Answer {
	if !s.good(r.Key) {
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = fmt.Fprint(w, `{"error":{"type":"authentication_error","message":"invalid key"}}`)
		return nil
	}
	s.mu.Lock()
	s.seen = append(s.seen, r)
	f := s.answer
	s.mu.Unlock()
	a := f(r)
	for k, v := range a.Header {
		w.Header().Set(k, v)
	}
	if a.Status != 0 && a.Status != http.StatusOK {
		w.WriteHeader(a.Status)
		if a.Body != "" {
			_, _ = fmt.Fprint(w, a.Body)
			return nil
		}
		_, _ = fmt.Fprintf(w, `{"error":{"type":"some_error","message":"you sent: %s"}}`, "SECRET INPUT")
		return nil
	}
	if a.Body != "" {
		_, _ = fmt.Fprint(w, a.Body)
		return nil
	}
	return &a
}

// decode reads the request's body into in, strictly: a field the fake does
// not know is one the plugin should not send.
func (s *Services) decode(w http.ResponseWriter, r *http.Request, path string, in any) ([]byte, bool) {
	var raw json.RawMessage
	err := json.NewDecoder(r.Body).Decode(&raw)
	if err == nil {
		dec := json.NewDecoder(strings.NewReader(string(raw)))
		dec.DisallowUnknownFields()
		err = dec.Decode(in)
	}
	if err != nil || r.Method != http.MethodPost || r.URL.Path != path || r.Header.Get("Content-Type") != "application/json" {
		s.t.Errorf("%s %s: %v: %s", r.Method, r.URL.Path, err, raw)
		w.WriteHeader(http.StatusBadRequest)
		return nil, false
	}
	return raw, true
}

func (s *Services) anthropic(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		System    []struct {
			Type         string            `json:"type"`
			Text         string            `json:"text"`
			CacheControl map[string]string `json:"cache_control"`
		} `json:"system"`
		Messages []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		OutputConfig struct {
			Effort string `json:"effort"`
			Format struct {
				Type   string          `json:"type"`
				Schema json.RawMessage `json:"schema"`
			} `json:"format"`
		} `json:"output_config"`
	}
	raw, ok := s.decode(w, r, "/v1/messages", &in)
	if !ok {
		return
	}
	if r.Header.Get("anthropic-version") == "" || in.MaxTokens < 1 || len(in.Messages) != 1 || in.Messages[0].Role != "user" ||
		in.OutputConfig.Format.Type != "json_schema" || len(in.System) > 0 && in.System[0].CacheControl["type"] != "ephemeral" {
		s.t.Errorf("anthropic: %s", raw)
	}
	req := Request{Provider: "anthropic", Key: r.Header.Get("x-api-key"), Model: in.Model, Input: in.Messages[0].Content,
		Effort: in.OutputConfig.Effort, Schema: in.OutputConfig.Format.Schema, Raw: raw}
	if len(in.System) > 0 {
		req.Instructions = in.System[0].Text
	}
	a := s.ask(w, req)
	if a == nil {
		return
	}
	if a.Stop == "" {
		a.Stop = "end_turn"
	}
	s.send(w, map[string]any{"id": "msg_1", "type": "message", "role": "assistant", "model": in.Model + "-1", "stop_reason": a.Stop,
		"content": []any{map[string]any{"type": "thinking", "thinking": ""}, map[string]any{"type": "text", "text": a.Text}},
		"usage":   map[string]any{"input_tokens": 10, "cache_read_input_tokens": 80, "cache_creation_input_tokens": 10, "output_tokens": 7}})
}

func (s *Services) openAI(w http.ResponseWriter, r *http.Request) {
	var in struct {
		Model     string `json:"model"`
		Store     *bool  `json:"store"`
		MaxTokens int    `json:"max_output_tokens"`
		Input     []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"input"`
		Reasoning struct {
			Effort string `json:"effort"`
		} `json:"reasoning"`
		Text struct {
			Format struct {
				Type   string          `json:"type"`
				Name   string          `json:"name"`
				Strict bool            `json:"strict"`
				Schema json.RawMessage `json:"schema"`
			} `json:"format"`
		} `json:"text"`
	}
	raw, ok := s.decode(w, r, "/v1/responses", &in)
	if !ok {
		return
	}
	f := in.Text.Format
	if in.Store == nil || *in.Store || in.MaxTokens < 1 || len(in.Input) == 0 || f.Type != "json_schema" || f.Name == "" || !f.Strict {
		s.t.Errorf("openai: %s", raw)
	}
	req := Request{Provider: "openai", Key: strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer "), Model: in.Model,
		Effort: in.Reasoning.Effort, Schema: f.Schema, Raw: raw}
	for _, m := range in.Input {
		if m.Role == "system" {
			req.Instructions = m.Content
		} else {
			req.Input = m.Content
		}
	}
	a := s.ask(w, req)
	if a == nil {
		return
	}
	status, content := "completed", map[string]any{"type": "output_text", "text": a.Text}
	switch a.Stop {
	case "incomplete":
		status = a.Stop
	case "refusal":
		content = map[string]any{"type": "refusal", "refusal": "no"}
	}
	s.send(w, map[string]any{"id": "resp_1", "object": "response", "model": in.Model + "-1", "status": status,
		"output": []any{map[string]any{"type": "reasoning", "summary": []any{}},
			map[string]any{"type": "message", "role": "assistant", "content": []any{content}}},
		"usage": map[string]any{"input_tokens": 100, "input_tokens_details": map[string]any{"cached_tokens": 80}, "output_tokens": 7}})
}

func (s *Services) openRouter(w http.ResponseWriter, r *http.Request) {
	key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	if r.Method == http.MethodGet && r.URL.Path == "/api/v1/key" {
		if !s.good(key) {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		_, _ = fmt.Fprintf(w, `{"data":{"label":"broker",%s,"usage":4.5}}`, s.limit)
		return
	}
	var in struct {
		Model     string `json:"model"`
		MaxTokens int    `json:"max_tokens"`
		Messages  []struct {
			Role    string `json:"role"`
			Content string `json:"content"`
		} `json:"messages"`
		Reasoning struct {
			Effort string `json:"effort"`
		} `json:"reasoning"`
		Provider struct {
			RequireParameters bool   `json:"require_parameters"`
			DataCollection    string `json:"data_collection"`
			ZeroRetention     bool   `json:"zdr"`
		} `json:"provider"`
		ResponseFormat struct {
			Type       string `json:"type"`
			JSONSchema struct {
				Name   string          `json:"name"`
				Strict bool            `json:"strict"`
				Schema json.RawMessage `json:"schema"`
			} `json:"json_schema"`
		} `json:"response_format"`
	}
	raw, ok := s.decode(w, r, "/api/v1/chat/completions", &in)
	if !ok {
		return
	}
	f := in.ResponseFormat
	if in.MaxTokens < 1 || !in.Provider.RequireParameters || in.Provider.DataCollection != "deny" || !in.Provider.ZeroRetention || f.Type != "json_schema" ||
		f.JSONSchema.Name == "" || !f.JSONSchema.Strict {
		s.t.Errorf("openrouter: %s", raw)
	}
	req := Request{Provider: "openrouter", Key: key, Model: in.Model, Effort: in.Reasoning.Effort, Schema: f.JSONSchema.Schema, Raw: raw}
	for _, m := range in.Messages {
		if m.Role == "system" {
			req.Instructions = m.Content
		} else {
			req.Input = m.Content
		}
	}
	a := s.ask(w, req)
	if a == nil {
		return
	}
	if a.Stop == "" {
		a.Stop = "stop"
	}
	s.send(w, map[string]any{"id": "gen_1", "object": "chat.completion", "model": in.Model, "created": time.Now().Unix(),
		"choices": []any{map[string]any{"finish_reason": a.Stop, "message": map[string]any{"role": "assistant", "content": a.Text}}},
		"usage": map[string]any{"prompt_tokens": 100, "completion_tokens": 7, "cost": 0.0001,
			"prompt_tokens_details": map[string]any{"cached_tokens": 80}}})
}

func (s *Services) send(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(v); err != nil {
		s.t.Error(err)
	}
}
