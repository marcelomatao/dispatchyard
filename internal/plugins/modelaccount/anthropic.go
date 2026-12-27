package modelaccount

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"time"
)

// anthropic calls the Messages API.
type anthropic struct{}

const anthropicVersion = "2026-10-21"

func (anthropic) address() string { return "https://api.anthropic.com" }
func (anthropic) path() string    { return "/v1/messages" }

func (anthropic) auth(h http.Header, key string) {
	h.Set("x-api-key", key)
	h.Set("anthropic-version", anthropicVersion)
}

func (anthropic) body(c call) any {
	type text struct {
		Type         string            `json:"type"`
		Text         string            `json:"text"`
		CacheControl map[string]string `json:"cache_control,omitempty"`
	}
	type message struct {
		Role    string `json:"role"`
		Content string `json:"content"`
	}
	type format struct {
		Type   string          `json:"type"`
		Schema json.RawMessage `json:"schema"`
	}
	type output struct {
		Effort string `json:"effort,omitempty"`
		Format format `json:"format"`
	}
	b := struct {
		Model        string    `json:"model"`
		MaxTokens    uint32    `json:"max_tokens"`
		System       []text    `json:"system,omitempty"`
		Messages     []message `json:"messages"`
		OutputConfig output    `json:"output_config"`
	}{
		Model: c.model, MaxTokens: c.maxOutputTokens, Messages: []message{{Role: "user", Content: c.input}},
		OutputConfig: output{Effort: c.effort, Format: format{Type: "json_schema", Schema: c.schema}},
	}
	if c.instructions != "" {
		b.System = []text{{Type: "text", Text: c.instructions, CacheControl: map[string]string{"type": "ephemeral"}}}
	}
	return b
}

func (anthropic) read(b []byte) (reply, error) {
	var in struct {
		Model   string `json:"model"`
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		StopReason string `json:"stop_reason"`
		Usage      struct {
			Input      uint64 `json:"input_tokens"`
			CacheRead  uint64 `json:"cache_read_input_tokens"`
			CacheWrite uint64 `json:"cache_creation_input_tokens"`
			Output     uint64 `json:"output_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return reply{}, err
	}
	r := reply{model: in.Model, input: in.Usage.Input + in.Usage.CacheRead + in.Usage.CacheWrite,
		cached: in.Usage.CacheRead, output: in.Usage.Output}
	switch in.StopReason {
	case "end_turn":
	case "refusal":
		r.outcome = refused
		return r, nil
	case "":
		return reply{}, errors.New("it names no stop_reason")
	default: // max_tokens, schema_enforcement_failed and any that may come
		r.outcome = unfinished
		return r, nil
	}
	var text strings.Builder
	for _, c := range in.Content {
		if c.Type == "text" {
			text.WriteString(c.Text)
		}
	}
	r.text = text.String()
	return r, nil
}

// overSpendLimit knows the answer by the start of its message, which the API
// documents: its status and kind are those of a request that is not valid.
func (anthropic) overSpendLimit(status int, b []byte) bool {
	var in struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	return status == http.StatusBadRequest && json.Unmarshal(b, &in) == nil &&
		strings.HasPrefix(in.Error.Message, "You have reached your specified ")
}

func (anthropic) quotas(h http.Header, _ time.Time) []quota {
	var out []quota
	for _, name := range []string{"requests", "tokens", "input-tokens", "output-tokens"} {
		p := "anthropic-ratelimit-" + name
		resets, err := time.Parse(time.RFC3339, h.Get(p+"-reset"))
		if q, ok := headerQuota(name, h.Get(p+"-limit"), h.Get(p+"-remaining"), resets, err == nil); ok {
			out = append(out, q)
		}
	}
	return out
}
