package config

import (
	"errors"
	"strings"
	"testing"
)

// The metrics page has a port of its own, in cluster mode only.
func TestValidateMetricsListen(t *testing.T) {
	metrics := func(v string) func(*Settings) { return func(s *Settings) { s.MetricsListen = v } }
	if err := with(goodCluster(), metrics(":9090")).Validate(); err != nil {
		t.Error(err)
	}
	for v, says := range map[string]string{"9090": "not a host:port", goodCluster().Listen: "is taken"} {
		if err := with(goodCluster(), metrics(v)).Validate(); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), says) {
			t.Errorf("%q: %v, want %q", v, err, says)
		}
	}
	if err := with(goodLocal(), metrics(":9090")).Validate(); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "metrics_listen has no effect in local mode") {
		t.Errorf("in local mode: %v", err)
	}
}

// The machines' settings go together, in cluster mode only, on a port of
// their own.
func TestValidateMachines(t *testing.T) {
	machines := func(s *Settings) {
		s.MachineListen = ":8444"
		s.MachineCACertFile = "/etc/dispatchyard/machine-ca.crt"
		s.MachineCAKeyFile = "/etc/dispatchyard/machine-ca.key"
	}
	if err := with(goodCluster(), machines).Validate(); err != nil {
		t.Errorf("all three: %v", err)
	}
	freePorts := func(s *Settings) { s.Listen, s.MachineListen = "127.0.0.1:0", "127.0.0.1:0" }
	if err := with(with(goodCluster(), machines), freePorts).Validate(); err != nil {
		t.Errorf("two free ports: %v", err)
	}
	for name, change := range map[string]func(*Settings){
		"no listen":       func(s *Settings) { s.MachineListen = "" },
		"no key":          func(s *Settings) { s.MachineCAKeyFile = "" },
		"not a host:port": func(s *Settings) { s.MachineListen = "8444" },
		"clusters with no port": func(s *Settings) {
			s.MachineListen, s.MachineCACertFile, s.MachineCAKeyFile, s.MachineClustersFile = "", "", "", "/etc/clusters.json"
		},
		"the same as listen": func(s *Settings) { s.MachineListen = s.Listen },
	} {
		s := with(with(goodCluster(), machines), change)
		if err := s.Validate(); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), "machine") {
			t.Errorf("%s: %v, want an ErrInvalid about machines", name, err)
		}
	}
	local := with(goodLocal(), machines)
	if err := local.Validate(); !errors.Is(err, ErrInvalid) || strings.Count(err.Error(), "no effect in local mode") != 3 {
		t.Errorf("in local mode: %v, want three settings with no effect", err)
	}
}
