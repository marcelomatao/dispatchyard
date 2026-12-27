package a2a

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/textproto"
	"net/url"
	"strconv"
	"strings"
	"syscall"
)

// The parts of A2A 1.0 that the plugin uses, as its JSON has them.
type (
	task struct {
		ID        string `json:"id"`
		ContextID string `json:"contextId"`
		Status    struct {
			State     string   `json:"state"`
			Message   *message `json:"message"`
			Timestamp string   `json:"timestamp"`
		} `json:"status"`
	}
	message struct {
		MessageID string `json:"messageId"`
		ContextID string `json:"contextId,omitempty"`
		TaskID    string `json:"taskId,omitempty"`
		Role      string `json:"role"`
		Parts     []part `json:"parts"`
	}
	// part holds one of Text and Data; the plugin leaves files out.
	part struct {
		Text      string          `json:"text,omitempty"`
		Data      json.RawMessage `json:"data,omitempty"`
		MediaType string          `json:"mediaType,omitempty"`
	}
	taskPage struct {
		Tasks         []task `json:"tasks"`
		NextPageToken string `json:"nextPageToken"`
	}
	sendRequest struct {
		Message       message `json:"message"`
		Configuration struct {
			ReturnImmediately bool `json:"returnImmediately"`
		} `json:"configuration"`
	}
)

const (
	inputRequired = "TASK_STATE_INPUT_REQUIRED"
	version       = "1.0"
	// maxBody is how much is read of an agent's reply that is no list.
	maxBody = 8 << 20
	// taskNotFound is A2A's JSON-RPC error for a task that is not there.
	taskNotFound = -32001
)

// errNoTask is a task that the agent does not have, or that waits for nothing.
var errNoTask = errors.New("a2a: no such task waits")

// errTooLong is a reply that is longer than what is read of it.
var errTooLong = errors.New("a2a: the agent's reply is too long")

// wire is one of A2A's protocol bindings.
type wire interface {
	// list gives a page of the tasks that wait for input. It reads at most
	// left bytes, and takes what it read off it.
	list(ctx context.Context, page string, left *int) (taskPage, error)
	get(ctx context.Context, id string) (task, error)
	send(ctx context.Context, m message) error
}

// transport makes the HTTP calls to one agent. Its errors hold neither the
// token nor what the agent said, which may hold anything.
type transport struct {
	client      *http.Client
	base, token string
}

// do makes one call and reads its reply, of at most left bytes, into out, or
// returns the HTTP status of a refusal. It takes what it read off left; nil
// means maxBody.
func (h *transport) do(ctx context.Context, method, path, contentType string, in, out any, left *int) (int, error) {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return 0, err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, h.base+path, body)
	if err != nil {
		return 0, errors.New("a2a: the address cannot be called")
	}
	req.Header.Set("A2A-Version", version)
	req.Header.Set("Accept", contentType+", application/json")
	if in != nil {
		req.Header.Set("Content-Type", contentType)
	}
	if h.token != "" {
		req.Header.Set("Authorization", "Bearer "+h.token)
	}
	res, err := h.client.Do(req)
	if err != nil {
		return 0, errors.New("a2a: the agent did not answer: " + reason(err))
	}
	defer func() { _ = res.Body.Close() }()
	if left == nil {
		most := maxBody
		left = &most
	}
	b, err := io.ReadAll(io.LimitReader(res.Body, int64(*left)+1))
	switch *left -= len(b); {
	case err != nil:
		return 0, errors.New("a2a: the agent's reply broke off")
	case *left < 0:
		*left = 0
		return 0, errTooLong
	}
	if res.StatusCode != http.StatusOK {
		return res.StatusCode, fmt.Errorf("a2a: the agent refused with HTTP status %d", res.StatusCode)
	}
	if out != nil && json.Unmarshal(b, out) != nil {
		return 0, errors.New("a2a: the agent's reply is not the JSON that A2A 1.0 has")
	}
	return res.StatusCode, nil
}

// reason says in one of a few fixed words why a call failed: the error's own
// may hold the address, its query or what the agent sent.
func reason(err error) string {
	var (
		slow   net.Error
		cert   *tls.CertificateVerificationError
		record tls.RecordHeaderError
		alert  tls.AlertError
		header textproto.ProtocolError
	)
	switch {
	case errors.Is(err, context.DeadlineExceeded) || errors.As(err, &slow) && slow.Timeout():
		return "timed out"
	case errors.Is(err, syscall.ECONNREFUSED):
		return "the connection was refused"
	case errors.As(err, &cert) || errors.As(err, &record) || errors.As(err, &alert) || errors.Is(err, http.ErrSchemeMismatch):
		return "no TLS connection that can be trusted"
	case errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, syscall.ECONNRESET) ||
		errors.As(err, &header) || strings.Contains(err.Error(), "malformed HTTP"):
		return "its answer was broken"
	}
	return "the call failed"
}

// rest is the HTTP+JSON binding.
type rest struct{ *transport }

const restType = "application/a2a+json"

func (r rest) list(ctx context.Context, page string, left *int) (taskPage, error) {
	q := url.Values{"status": {inputRequired}, "pageSize": {strconv.Itoa(pageSize)}, "historyLength": {"0"}}
	if page != "" {
		q.Set("pageToken", page)
	}
	var out taskPage
	_, err := r.do(ctx, http.MethodGet, "/tasks?"+q.Encode(), restType, nil, &out, left)
	return out, err
}

func (r rest) get(ctx context.Context, id string) (task, error) {
	var out task
	code, err := r.do(ctx, http.MethodGet, "/tasks/"+url.PathEscape(id)+"?historyLength=0", restType, nil, &out, nil)
	if code == http.StatusNotFound {
		return out, errNoTask
	}
	return out, err
}

func (r rest) send(ctx context.Context, m message) error {
	in := sendRequest{Message: m}
	in.Configuration.ReturnImmediately = true
	code, err := r.do(ctx, http.MethodPost, "/message:send", restType, in, nil, nil)
	if code == http.StatusNotFound {
		return errNoTask
	}
	return err
}

// jsonrpc is the JSON-RPC binding.
type jsonrpc struct{ *transport }

func (j jsonrpc) call(ctx context.Context, method string, params, result any, left *int) error {
	in := map[string]any{"jsonrpc": "2.0", "id": 1, "method": method, "params": params}
	var out struct {
		Result json.RawMessage `json:"result"`
		Error  *struct {
			Code int `json:"code"`
		} `json:"error"`
	}
	_, err := j.do(ctx, http.MethodPost, "", "application/json", in, &out, left)
	switch {
	case err != nil:
		return err
	case out.Error != nil && out.Error.Code == taskNotFound:
		return errNoTask
	case out.Error != nil:
		return fmt.Errorf("a2a: the agent refused %s with error %d", method, out.Error.Code)
	case len(out.Result) == 0 || result != nil && json.Unmarshal(out.Result, result) != nil:
		return errors.New("a2a: the agent's reply is not the JSON that A2A 1.0 has")
	}
	return nil
}

func (j jsonrpc) list(ctx context.Context, page string, left *int) (taskPage, error) {
	params := map[string]any{"status": inputRequired, "pageSize": pageSize, "historyLength": 0}
	if page != "" {
		params["pageToken"] = page
	}
	var out taskPage
	err := j.call(ctx, "ListTasks", params, &out, left)
	return out, err
}

func (j jsonrpc) get(ctx context.Context, id string) (task, error) {
	var out task
	err := j.call(ctx, "GetTask", map[string]any{"id": id, "historyLength": 0}, &out, nil)
	return out, err
}

func (j jsonrpc) send(ctx context.Context, m message) error {
	in := sendRequest{Message: m}
	in.Configuration.ReturnImmediately = true
	return j.call(ctx, "SendMessage", in, nil, nil)
}
