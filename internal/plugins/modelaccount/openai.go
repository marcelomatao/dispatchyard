package modelaccount

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"
)

// openAI calls the Responses API, and has it store nothing.
type openAI struct{}

func (openAI) address() string { return "https://api.openai.com" }
func (openAI) path() string    { return "/v1/responses" }

func (openAI) auth(h http.Header, key string) { h.Set("Authorization", "Bearer "+key) }

type roleText struct {
	Role    string `json:"role"`
	Content string `json:"content"`
}

func (openAI) body(c call) any {
	type text struct {
		Format jsonFormat `json:"format"`
	}
	b := struct {
		Model           string            `json:"model"`
		Store           bool              `json:"store"`
		MaxOutputTokens uint32            `json:"max_output_tokens"`
		Input           []roleText        `json:"input"`
		Reasoning       map[string]string `json:"reasoning,omitempty"`
		Text            text              `json:"text"`
	}{
		Model: c.model, MaxOutputTokens: c.maxOutputTokens, Input: messages(c),
		Text: text{Format: jsonFormat{Type: "json_schema", Name: formatName, Strict: true, Schema: c.schema}},
	}
	if c.effort != "" {
		b.Reasoning = map[string]string{"effort": c.effort}
	}
	return b
}

// messages are c's instructions, when it has any, and its input.
func messages(c call) []roleText {
	var out []roleText
	if c.instructions != "" {
		out = append(out, roleText{Role: "system", Content: c.instructions})
	}
	return append(out, roleText{Role: "user", Content: c.input})
}

func (openAI) read(b []byte) (reply, error) {
	var in struct {
		Model  string `json:"model"`
		Status string `json:"status"`
		Output []struct {
			Type    string `json:"type"`
			Content []struct {
				Type string `json:"type"`
				Text string `json:"text"`
			} `json:"content"`
		} `json:"output"`
		Usage struct {
			Input        uint64 `json:"input_tokens"`
			Output       uint64 `json:"output_tokens"`
			InputDetails struct {
				Cached uint64 `json:"cached_tokens"`
			} `json:"input_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return reply{}, err
	}
	r := reply{model: in.Model, input: in.Usage.Input, cached: in.Usage.InputDetails.Cached, output: in.Usage.Output}
	switch in.Status {
	case "completed":
	case "incomplete":
		r.outcome = unfinished
		return r, nil
	default:
		return reply{}, fmt.Errorf("its status is %.40q", in.Status)
	}
	var text strings.Builder
	for _, o := range in.Output {
		for _, c := range o.Content {
			switch {
			case o.Type != "message":
			case c.Type == "refusal":
				r.outcome = refused
				return r, nil
			case c.Type == "output_text":
				text.WriteString(c.Text)
			}
		}
	}
	r.text = text.String()
	return r, nil
}

// quotas reads the x-ratelimit headers, whose resets are how long from now.
func (openAI) quotas(h http.Header, now time.Time) []quota {
	var out []quota
	for _, name := range []string{"requests", "tokens", "project-tokens"} {
		in, err := time.ParseDuration(h.Get("x-ratelimit-reset-" + name))
		if q, ok := headerQuota(name, h.Get("x-ratelimit-limit-"+name), h.Get("x-ratelimit-remaining-"+name),
			now.Add(in), err == nil && in >= 0); ok {
			out = append(out, q)
		}
	}
	return out
}
