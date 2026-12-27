package modelaccount

import (
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strings"
	"time"
)

// openRouter calls the chat completions API, and lets OpenRouter pass a
// call on only to endpoints of zero data retention, at providers that don't
// train on it, and that hold the answer to its schema.
type openRouter struct{}

func (openRouter) address() string { return "https://openrouter.ai" }
func (openRouter) path() string    { return "/api/v1/chat/completions" }

func (openRouter) auth(h http.Header, key string) { h.Set("Authorization", "Bearer "+key) }

func (openRouter) body(c call) any {
	type route struct {
		RequireParameters bool   `json:"require_parameters"`
		DataCollection    string `json:"data_collection"`
		ZeroRetention     bool   `json:"zdr"`
	}
	type format struct {
		Type       string     `json:"type"`
		JSONSchema jsonFormat `json:"json_schema"`
	}
	b := struct {
		Model          string            `json:"model"`
		MaxTokens      uint32            `json:"max_tokens"`
		Messages       []roleText        `json:"messages"`
		Reasoning      map[string]string `json:"reasoning,omitempty"`
		Provider       route             `json:"provider"`
		ResponseFormat format            `json:"response_format"`
	}{
		Model: c.model, MaxTokens: c.maxOutputTokens, Messages: messages(c),
		Provider: route{RequireParameters: true, DataCollection: "deny", ZeroRetention: true},
		ResponseFormat: format{Type: "json_schema",
			JSONSchema: jsonFormat{Name: formatName, Strict: true, Schema: c.schema}},
	}
	if c.effort != "" {
		b.Reasoning = map[string]string{"effort": c.effort}
	}
	return b
}

func (openRouter) read(b []byte) (reply, error) {
	var in struct {
		Model   string `json:"model"`
		Choices []struct {
			FinishReason string          `json:"finish_reason"`
			Error        json.RawMessage `json:"error"`
			Message      struct {
				Content *string `json:"content"`
				Refusal *string `json:"refusal"`
			} `json:"message"`
		} `json:"choices"`
		Usage struct {
			Input        uint64 `json:"prompt_tokens"`
			Output       uint64 `json:"completion_tokens"`
			InputDetails struct {
				Cached uint64 `json:"cached_tokens"`
			} `json:"prompt_tokens_details"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return reply{}, err
	}
	if len(in.Choices) == 0 {
		return reply{}, errors.New("it holds no choice")
	}
	c := in.Choices[0]
	r := reply{model: in.Model, input: in.Usage.Input, cached: in.Usage.InputDetails.Cached, output: in.Usage.Output}
	switch {
	case c.FinishReason == "error" || len(c.Error) > 0 && string(c.Error) != "null":
		return reply{}, errors.New("the model's provider failed")
	case c.FinishReason == "content_filter" || c.Message.Refusal != nil && *c.Message.Refusal != "":
		r.outcome = refused
	case c.FinishReason != "stop" || c.Message.Content == nil:
		r.outcome = unfinished
	default:
		r.text = *c.Message.Content
	}
	return r, nil
}

func (openRouter) quotas(http.Header, time.Time) []quota { return nil }

func (openRouter) quotaPath() string { return "/api/v1/key" }

// never is when a limit that does not reset is said to.
var never = time.Date(9999, 12, 31, 0, 0, 0, 0, time.UTC)

// readQuotas reads the key's spending limit, in cents. A key whose limit is
// null has none.
func (openRouter) readQuotas(b []byte, now time.Time) ([]quota, error) {
	var in struct {
		Data struct {
			Limit     json.RawMessage `json:"limit"`
			Remaining *float64        `json:"limit_remaining"`
			Reset     *string         `json:"limit_reset"`
		} `json:"data"`
	}
	if err := json.Unmarshal(b, &in); err != nil {
		return nil, err
	}
	d := in.Data
	if string(d.Limit) == "null" {
		return nil, nil
	}
	var dollars float64
	if json.Unmarshal(d.Limit, &dollars) != nil || d.Remaining == nil {
		return nil, errors.New("it does not say the key's limit and what remains of it")
	}
	limit, left := cents(dollars), cents(*d.Remaining)
	reset := ""
	if d.Reset != nil {
		reset = strings.ToLower(*d.Reset)
	}
	return []quota{{name: "spend-cents", limit: max(limit, 1), used: max(limit, 1) - min(left, limit), resetsAt: nextReset(reset, now)}}, nil
}

// cents is dollars in whole cents, rounded down.
func cents(dollars float64) uint64 {
	c := math.Floor(dollars*100 + 1e-6)
	if !(c > 0) || c > 1e15 {
		return 0
	}
	return uint64(c)
}

// nextReset is when a limit that resets each day, week or month, all in UTC
// and weeks on Monday, does so next after now.
func nextReset(every string, now time.Time) time.Time {
	y, m, d := now.UTC().Date()
	switch every {
	case "daily":
		return time.Date(y, m, d+1, 0, 0, 0, 0, time.UTC)
	case "weekly":
		// Sunday is 0: one day before Monday.
		return time.Date(y, m, d+1+int(7-now.UTC().Weekday())%7, 0, 0, 0, 0, time.UTC)
	case "monthly":
		return time.Date(y, m+1, 1, 0, 0, 0, 0, time.UTC)
	}
	return never
}
