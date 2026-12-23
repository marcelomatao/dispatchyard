package feed

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/lease"
)

func TestKinds(t *testing.T) {
	if got := Kinds(); !slices.Equal(got, []string{"agent", "blocker", "answer", "lease"}) {
		t.Errorf("Kinds() = %v", got)
	}
	k := Kinds()
	k[0] = "other"
	if Kinds()[0] != "agent" {
		t.Error("changing the slice Kinds returned changed the kinds")
	}
}

// Each kind is the events whose type starts with its prefix, and no other
// events: not the sealing keys' events, nor a type that only looks alike.
func TestKindOf(t *testing.T) {
	for typ, want := range map[string]string{
		agentsession.TypeRegistered:              "agent",
		agentsession.TypeHeartbeat:               "agent",
		agentsession.TypeStale:                   "agent",
		blocker.RaisedType:                       "blocker",
		"dev.dispatchyard.answer.given":          "answer",
		lease.TypeGranted:                        "lease",
		"dev.dispatchyard.sealing.key_destroyed": "",
		"dev.dispatchyard.agentx.session":        "",
		"dev.dispatchyard.blocker":               "",
		"dev.dispatchyard.blocker.":              "",
		"com.example.agent.session.registered":   "",
		"":                                       "",
	} {
		if got := KindOf(typ); got != want {
			t.Errorf("KindOf(%q) = %q, want %q", typ, got, want)
		}
	}
}

func TestCheckKinds(t *testing.T) {
	for name, c := range map[string]struct {
		in   []string
		want []string
	}{
		"one":          {[]string{"blocker"}, []string{"blocker"}},
		"all":          {[]string{"answer", "agent", "blocker"}, []string{"answer", "agent", "blocker"}},
		"repeats kept": {[]string{"agent", "agent"}, []string{"agent"}},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := CheckKinds(c.in)
			if err != nil || !slices.Equal(got, c.want) {
				t.Errorf("CheckKinds(%v) = %v, %v; want %v", c.in, got, err, c.want)
			}
		})
	}
}

func TestCheckKindsRefuses(t *testing.T) {
	for name, c := range map[string]struct {
		in   []string
		want string
	}{
		"none":           {nil, "no kinds"},
		"unknown":        {[]string{"machine"}, `unknown kind "machine"`},
		"empty":          {[]string{""}, `unknown kind ""`},
		"a prefix":       {[]string{"dev.dispatchyard.agent."}, "unknown kind"},
		"too many":       {[]string{"agent", "agent", "blocker", "answer", "lease"}, "at most 4"},
		"a line break":   {[]string{"agent\nanswer"}, `"agent\nanswer"`},
		"case is exact":  {[]string{"Agent"}, `unknown kind "Agent"`},
		"one bad of two": {[]string{"agent", "leases"}, `unknown kind "leases"`},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := CheckKinds(c.in)
			var r *Refusal
			if !errors.As(err, &r) || !strings.Contains(err.Error(), c.want) || got != nil {
				t.Errorf("CheckKinds(%q) = %v, %v; want a refusal that says %q", c.in, got, err, c.want)
			}
		})
	}
}
