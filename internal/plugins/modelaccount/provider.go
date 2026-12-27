package modelaccount

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"
	"time"
)

// call is one request to a model, checked.
type call struct {
	model, instructions, input, effort string
	schema                             json.RawMessage
	maxOutputTokens                    uint32
}

// outcome is how a call that the provider answered ended.
type outcome int

const (
	done outcome = iota
	refused
	unfinished
)

// reply is what a provider answered.
type reply struct {
	outcome               outcome
	text, model           string
	input, cached, output uint64
}

// provider is how one provider's API is called. It holds no state.
type provider interface {
	// address is where the API is.
	address() string
	// path is where a model is called, under the address, and body what is
	// sent there.
	path() string
	body(c call) any
	// auth sets the headers that carry key.
	auth(h http.Header, key string)
	// read reads the body of an answer with status 200.
	read(b []byte) (reply, error)
	// quotas reads what an answer's headers say at now of the quotas of the
	// model that was called.
	quotas(h http.Header, now time.Time) []quota
}

// asker is a provider that says an account's quotas when asked.
type asker interface {
	quotaPath() string
	// readQuotas reads all of them: none means that the account has no limit.
	readQuotas(b []byte, now time.Time) ([]quota, error)
}

// spendLimiter is a provider that has a status of its own for an account that
// reached the spending limit its owner set.
type spendLimiter interface {
	overSpendLimit(status int, b []byte) bool
}

var providers = map[string]provider{
	"anthropic": anthropic{}, "openai": openAI{}, "openrouter": openRouter{},
}

// headerQuota reads one quota from its limit, what remains and when it
// resets. ok is false when a value is missing or is not what it should be.
func headerQuota(name, limit, remaining string, resets time.Time, ok bool) (quota, bool) {
	l, err1 := strconv.ParseUint(strings.TrimSpace(limit), 10, 64)
	r, err2 := strconv.ParseUint(strings.TrimSpace(remaining), 10, 64)
	if !ok || err1 != nil || err2 != nil || l == 0 {
		return quota{}, false
	}
	return quota{name: name, limit: l, used: l - min(r, l), resetsAt: resets}, true
}

// jsonFormat is the answer format OpenAI's API and those like it take.
type jsonFormat struct {
	Type   string          `json:"type,omitempty"`
	Name   string          `json:"name"`
	Strict bool            `json:"strict"`
	Schema json.RawMessage `json:"schema"`
}

// formatName is what the answer's format is called where it needs a name.
const formatName = "answer"
