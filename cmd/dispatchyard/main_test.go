package main

import (
	"os"
	"os/signal"
	"slices"
	"syscall"
	"testing"
)

// A closed terminal stops a server as SIGTERM does, unless nohup started it.
func TestStopSignals(t *testing.T) {
	if signal.Ignored(syscall.SIGHUP) {
		t.Skip("the tests themselves run with SIGHUP ignored")
	}
	if got := stopSignals(); !slices.Contains(got, os.Signal(syscall.SIGHUP)) || !slices.Contains(got, os.Signal(syscall.SIGTERM)) {
		t.Errorf("stopSignals() = %v, want SIGHUP and SIGTERM in it", got)
	}
	signal.Ignore(syscall.SIGHUP)
	defer signal.Reset(syscall.SIGHUP)
	if got := stopSignals(); slices.Contains(got, os.Signal(syscall.SIGHUP)) {
		t.Errorf("stopSignals() with SIGHUP ignored = %v, want it left out", got)
	}
}
