// Package contract holds the tests every plugin of a kind must pass: the
// promises its protocol makes, checked through the plugin's own socket
// once the host has started and configured it. A plugin's integration
// tests call the suite of its kind, so a plugin that breaks a promise
// fails there, whoever wrote it. Package plugintest starts the plugin.
package contract

import (
	"context"
	"testing"
	"time"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
)

// describes checks the plugin says it is of kind, with a name and a
// version.
func describes(t *testing.T, conn grpc.ClientConnInterface, kind string) {
	t.Helper()
	d, err := pluginv1.NewPluginClient(conn).Describe(t.Context(), &pluginv1.DescribeRequest{})
	if err != nil || d.GetKind() != kind || d.GetName() == "" || d.GetVersion() == "" {
		t.Errorf("Describe = %v, %v; want a plugin of kind %s with a name and a version", d, err, kind)
	}
}

// refused checks err is a refusal with code want.
func refused(t *testing.T, what string, err error, want codes.Code) {
	t.Helper()
	if status.Code(err) != want {
		t.Errorf("%s: %v, want %s", what, err, want)
	}
}

// CallWait bounds a suite's call that is not a step's run: a plugin that
// never answers fails, and does not hang the test.
const CallWait = 30 * time.Second

// ctx is the context of one call a suite makes, within CallWait.
func ctx(t *testing.T) context.Context {
	c, cancel := context.WithTimeout(t.Context(), CallWait)
	t.Cleanup(cancel)
	return c
}
