package config

import (
	"errors"
	"slices"
	"strings"
	"testing"
)

var registryServers = []string{"https://auth.example.test", "https://id.example.test/realms/agents"}

func TestLoadAgentsAccepts(t *testing.T) {
	file := `{"agents": [
		{"name": "build-bot", "issuer": "https://auth.example.test", "client_id": "build-bot",
		 "owner": "alice", "customer": "acme"},
		{"name": "review-bot", "issuer": "https://id.example.test/realms/agents",
		 "client_id": "build-bot", "owner": "bob", "customer": "globex"}
	]}`
	got, err := LoadAgents(writeFile(t, file), registryServers)
	if err != nil {
		t.Fatalf("LoadAgents() error = %v", err)
	}
	want := []Agent{
		{Name: "build-bot", Issuer: "https://auth.example.test", ClientID: "build-bot",
			Owner: "alice", Customer: "acme"},
		{Name: "review-bot", Issuer: "https://id.example.test/realms/agents", ClientID: "build-bot",
			Owner: "bob", Customer: "globex"},
	}
	if !slices.Equal(got, want) {
		t.Errorf("LoadAgents() =\n %+v\nwant\n %+v", got, want)
	}
}

func TestLoadAgentsRefuses(t *testing.T) {
	const ok = `"name": "a", "issuer": "https://auth.example.test", "client_id": "c", ` +
		`"owner": "o", "customer": "k"`
	tests := []struct {
		name    string
		file    string
		wantMsg []string
	}{
		{name: "not JSON", file: `agents = []`, wantMsg: []string{"agents_file"}},
		{name: "no agents", file: `{"agents": []}`, wantMsg: []string{"no agents"}},
		{name: "unknown top-level key", file: `{"agents": [{` + ok + `}], "extra": 1}`,
			wantMsg: []string{`"extra"`}},
		{name: "top-level key in the wrong case", file: `{"Agents": [{` + ok + `}]}`,
			wantMsg: []string{`"Agents"`}},
		{name: "unknown agent key", file: `{"agents": [{` + ok + `, "scope": "all"}]}`,
			wantMsg: []string{"agent 1", `"scope"`}},
		{name: "agent key in the wrong case", file: `{"agents": [{` +
			strings.Replace(ok, `"owner"`, `"Owner"`, 1) + `}]}`,
			wantMsg: []string{"agent 1", `"Owner"`}},
		{name: "missing owner", file: `{"agents": [{` +
			strings.Replace(ok, `"owner": "o"`, `"owner": ""`, 1) + `}]}`,
			wantMsg: []string{"agent 1", "owner"}},
		{
			name:    "a customer that is no id",
			file:    `{"agents": [{` + strings.Replace(ok, `"customer": "k"`, `"customer": "acme,globex"`, 1) + `}]}`,
			wantMsg: []string{"agent 1", `customer "acme,globex" is not a customer's id`},
		},
		{name: "missing customer", file: `{"agents": [{"name": "a", ` +
			`"issuer": "https://auth.example.test", "client_id": "c", "owner": "o"}]}`,
			wantMsg: []string{"agent 1", "customer"}},
		{name: "white space around a value", file: `{"agents": [{` +
			strings.Replace(ok, `"name": "a"`, `"name": " a"`, 1) + `}]}`,
			wantMsg: []string{"agent 1", "name"}},
		{name: "control character in a value", file: `{"agents": [{` +
			strings.Replace(ok, `"client_id": "c"`, `"client_id": "c\n"`, 1) + `}]}`,
			wantMsg: []string{"agent 1", "client_id"}},
		{name: "issuer not configured", file: `{"agents": [{` +
			strings.Replace(ok, "https://auth.example.test", "https://evil.example.test", 1) + `}]}`,
			wantMsg: []string{"agent 1", "agent_auth_servers"}},
		{name: "two agents with one name", file: `{"agents": [{` + ok + `}, {` +
			strings.Replace(ok, `"client_id": "c"`, `"client_id": "d"`, 1) + `}]}`,
			wantMsg: []string{"agent 2", `name "a"`}},
		{name: "two agents with one client", file: `{"agents": [{` + ok + `}, {` +
			strings.Replace(ok, `"name": "a"`, `"name": "b"`, 1) + `}]}`,
			wantMsg: []string{"agent 2", `client "c"`}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := LoadAgents(writeFile(t, tc.file), registryServers)
			if !errors.Is(err, ErrInvalid) {
				t.Fatalf("LoadAgents() error = %v, want ErrInvalid", err)
			}
			if got != nil {
				t.Errorf("LoadAgents() = %v, want nil on error", got)
			}
			for _, w := range tc.wantMsg {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error does not mention %q:\n%v", w, err)
				}
			}
		})
	}
}

func TestLoadAgentsRefusesAMissingOrHugeFile(t *testing.T) {
	if _, err := LoadAgents(t.TempDir()+"/none.json", registryServers); err == nil {
		t.Error("LoadAgents() of a missing file = nil error")
	}
	big := `{"agents": [], "x": "` + strings.Repeat("a", maxFileSize) + `"}`
	if _, err := LoadAgents(writeFile(t, big), registryServers); !errors.Is(err, ErrInvalid) {
		t.Errorf("LoadAgents() of a huge file error = %v, want ErrInvalid", err)
	}
}
