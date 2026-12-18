package grpctransport

import (
	"net"
	"testing"

	"google.golang.org/grpc/peer"

	"github.com/marcelomatao/dispatchyard/internal/identity/local"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

func TestLocalOwner(t *testing.T) {
	const owner = 1000
	auth := LocalOwner{UID: owner}
	tests := []struct {
		name string
		addr net.Addr // nil: no peer in the context
		ok   bool
	}{
		{name: "the owner on the socket", addr: local.Peer{UID: owner, PID: 42}, ok: true},
		{name: "another user on the socket", addr: local.Peer{UID: owner + 1, PID: 42}},
		{name: "root on the socket", addr: local.Peer{UID: 0, PID: 1}},
		{name: "a TCP caller", addr: &net.TCPAddr{IP: net.IPv4(127, 0, 0, 1), Port: 5555}},
		{name: "a unix caller the socket did not check", addr: &net.UnixAddr{Name: "@", Net: "unix"}},
		{name: "no peer"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			if tc.addr != nil {
				ctx = peer.NewContext(ctx, &peer.Peer{Addr: tc.addr})
			}
			got, err := auth.Authenticate(ctx, "/x/Y")
			if !tc.ok {
				if err == nil {
					t.Fatal("Authenticate() = nil error, want a refusal")
				}
				return
			}
			if err != nil {
				t.Fatalf("Authenticate() error = %v", err)
			}
			id, ok := role.FromContext(got)
			if !ok {
				t.Fatal("the context holds no identity")
			}
			if id.Name != "uid=1000" {
				t.Errorf("Name = %q, want uid=1000", id.Name)
			}
			// The owner of a single-user install is its operator for
			// every level, and not an admin.
			if !id.Has(role.Operator) || id.Has(role.Admin) || !role.MayAnswer(id, role.LevelD) {
				t.Errorf("the owner's identity = roles %v up to %v, want the local owner's",
					id.Roles(), id.MaxLevel())
			}
		})
	}
}
