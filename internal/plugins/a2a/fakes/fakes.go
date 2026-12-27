// Package fakes has an A2A agent for tests: tasks that wait for input, over
// the HTTP+JSON and JSON-RPC bindings of A2A 1.0. It is written from the
// protocol's specification, not from the plugin, so that the plugin's tests
// check it against the one and not itself.
package fakes

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

// Agent is an A2A agent. Its zero value has no tasks and asks for no token.
type Agent struct {
	// Token is the bearer token its callers must show, or none.
	Token string
	// Bare agents give their messages no id and their tasks no time, and Deaf
	// ones find the task of no message they are sent. Set them before use.
	Bare, Deaf bool

	mu    sync.Mutex
	tasks []*task
	sent  []Message
	down  bool
	asked int
}

// Message is what a caller sent to a task.
type Message struct {
	ID, TaskID, ContextID, Role string
	// Text is its text part, and Data its data part of media type DataType.
	Text     string
	Data     json.RawMessage
	DataType string
}

type task struct {
	id, context, state string
	message            map[string]any
	at                 time.Time
}

// Ask has a new task wait for input with parts as its status message, each a
// part as A2A's JSON has it, and returns the task's id.
func (a *Agent) Ask(parts ...map[string]any) string {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked++
	t := &task{id: fmt.Sprintf("task:%d", a.asked), context: fmt.Sprintf("ctx-%d", a.asked)}
	a.tasks = append(a.tasks, t)
	a.wait(t, parts)
	return t.id
}

// AskAgain has the task id wait for input once more.
func (a *Agent) AskAgain(id string, parts ...map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.asked++
	a.wait(a.find(id), parts)
}

// Reword has the task id wait on parts in place of what it said, in the same
// message.
func (a *Agent) Reword(id string, parts ...map[string]any) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.find(id).message["parts"] = parts
}

func (a *Agent) wait(t *task, parts []map[string]any) {
	t.state, t.at = "TASK_STATE_INPUT_REQUIRED", time.Now().UTC()
	t.message = nil
	if len(parts) > 0 {
		t.message = map[string]any{"messageId": fmt.Sprintf("m-%d", a.asked), "taskId": t.id, "contextId": t.context, "role": "ROLE_AGENT", "parts": parts}
	}
	if a.Bare {
		t.at = time.Time{}
		delete(t.message, "messageId")
	}
}

// Cancel ends the task id without an answer.
func (a *Agent) Cancel(id string) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.find(id).state = "TASK_STATE_CANCELED"
}

// Down makes the agent refuse every call, or answer again.
func (a *Agent) Down(down bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.down = down
}

// Sent are the messages the agent was sent.
func (a *Agent) Sent() []Message {
	a.mu.Lock()
	defer a.mu.Unlock()
	return append([]Message(nil), a.sent...)
}

func (a *Agent) find(id string) *task {
	for _, t := range a.tasks {
		if t.id == id {
			return t
		}
	}
	return nil
}

func (t *task) json() map[string]any {
	st := map[string]any{"state": t.state}
	if !t.at.IsZero() {
		st["timestamp"] = t.at.Format("2006-01-02T15:04:05.000Z")
	}
	if t.message != nil {
		st["message"] = t.message
	}
	return map[string]any{"id": t.id, "contextId": t.context, "status": st}
}

// fault is an error as each binding has it.
type fault struct {
	http, rpc int
	status    string
}

var (
	notFound = &fault{http.StatusNotFound, -32001, "NOT_FOUND"}
	invalid  = &fault{http.StatusBadRequest, -32602, "INVALID_ARGUMENT"}
	ended    = &fault{http.StatusBadRequest, -32004, "FAILED_PRECONDITION"}
)

// ServeHTTP serves the JSON-RPC binding at the root and the HTTP+JSON one
// under it.
func (a *Agent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	a.mu.Lock()
	defer a.mu.Unlock()
	switch {
	case a.down:
		http.Error(w, "busy", http.StatusServiceUnavailable)
	case a.Token != "" && r.Header.Get("Authorization") != "Bearer "+a.Token:
		w.WriteHeader(http.StatusUnauthorized)
	case r.Header.Get("A2A-Version") != "1.0":
		a.rest(w, nil, invalid)
	case r.Method == http.MethodPost && r.URL.Path == "/":
		a.rpc(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/tasks":
		q := r.URL.Query()
		size, _ := strconv.Atoi(q.Get("pageSize"))
		res, f := a.list(q.Get("status"), size, q.Get("pageToken"))
		a.rest(w, res, f)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/tasks/"):
		res, f := a.get(strings.TrimPrefix(r.URL.Path, "/tasks/"))
		a.rest(w, res, f)
	case r.Method == http.MethodPost && r.URL.Path == "/message:send" && r.Header.Get("Content-Type") == "application/a2a+json":
		var in sendRequest
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			a.rest(w, nil, invalid)
			return
		}
		res, f := a.send(in)
		a.rest(w, res, f)
	default:
		http.NotFound(w, r)
	}
}

func (a *Agent) rest(w http.ResponseWriter, res any, f *fault) {
	w.Header().Set("Content-Type", "application/a2a+json")
	if f != nil {
		w.WriteHeader(f.http)
		res = map[string]any{"error": map[string]any{"code": f.http, "status": f.status, "message": "refused"}}
	}
	_ = json.NewEncoder(w).Encode(res)
}

func (a *Agent) rpc(w http.ResponseWriter, r *http.Request) {
	var in struct {
		JSONRPC string          `json:"jsonrpc"`
		ID      json.RawMessage `json:"id"`
		Method  string          `json:"method"`
		Params  json.RawMessage `json:"params"`
	}
	var res any
	f := invalid
	if r.Header.Get("Content-Type") == "application/json" && json.NewDecoder(r.Body).Decode(&in) == nil && in.JSONRPC == "2.0" {
		var p struct {
			sendRequest
			ID        string `json:"id"`
			Status    string `json:"status"`
			PageSize  int    `json:"pageSize"`
			PageToken string `json:"pageToken"`
		}
		_ = json.Unmarshal(in.Params, &p)
		switch in.Method {
		case "ListTasks":
			res, f = a.list(p.Status, p.PageSize, p.PageToken)
		case "GetTask":
			res, f = a.get(p.ID)
		case "SendMessage":
			res, f = a.send(p.sendRequest)
		}
	}
	out := map[string]any{"jsonrpc": "2.0", "id": in.ID, "result": res}
	if f != nil {
		delete(out, "result")
		out["error"] = map[string]any{"code": f.rpc, "message": "refused"}
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(out)
}

func (a *Agent) list(state string, size int, token string) (any, *fault) {
	from, err := strconv.Atoi("0" + token)
	if err != nil || size < 1 || size > 100 {
		return nil, invalid
	}
	tasks, next, seen := []any{}, "", 0
	for _, t := range a.tasks {
		if state != "" && t.state != state {
			continue
		}
		if seen++; seen <= from {
			continue
		}
		if len(tasks) == size {
			next = strconv.Itoa(from + size)
			break
		}
		tasks = append(tasks, t.json())
	}
	return map[string]any{"tasks": tasks, "nextPageToken": next, "pageSize": size, "totalSize": len(a.tasks)}, nil
}

func (a *Agent) get(id string) (any, *fault) {
	t := a.find(id)
	if t == nil {
		return nil, notFound
	}
	return t.json(), nil
}

type sendRequest struct {
	Message struct {
		MessageID string `json:"messageId"`
		TaskID    string `json:"taskId"`
		ContextID string `json:"contextId"`
		Role      string `json:"role"`
		Parts     []struct {
			Text      string          `json:"text"`
			Data      json.RawMessage `json:"data"`
			MediaType string          `json:"mediaType"`
		} `json:"parts"`
	} `json:"message"`
}

func (a *Agent) send(in sendRequest) (any, *fault) {
	m := in.Message
	t := a.find(m.TaskID)
	switch {
	case t == nil || a.Deaf:
		return nil, notFound
	case m.MessageID == "" || m.Role != "ROLE_USER" || m.ContextID != t.context || len(m.Parts) == 0:
		return nil, invalid
	case t.state != "TASK_STATE_INPUT_REQUIRED":
		return nil, ended
	}
	got := Message{ID: m.MessageID, TaskID: m.TaskID, ContextID: m.ContextID, Role: m.Role}
	for _, p := range m.Parts {
		if (p.Text == "") == (p.Data == nil) {
			return nil, invalid
		}
		if p.Data != nil {
			got.Data, got.DataType = p.Data, p.MediaType
		} else {
			got.Text = p.Text
		}
	}
	a.sent = append(a.sent, got)
	t.state, t.message, t.at = "TASK_STATE_WORKING", nil, time.Now().UTC()
	return map[string]any{"task": t.json()}, nil
}
