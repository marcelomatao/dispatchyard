package grpctransport

import (
	"context"
	"errors"
	"strconv"

	"google.golang.org/grpc/peer"

	"github.com/marcelomatao/dispatchyard/internal/identity/local"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// LocalOwner identifies the callers of a local-mode broker. A call that came
// through the socket of identity/local from a process of the account whose
// user id is UID runs as that account, with role.LocalOwner: the operator of
// a single-user install. Every other call, one over TCP included, carries no
// identity and is refused, since nothing says who made it.
type LocalOwner struct {
	// UID is the user id of the account that owns the broker, which the
	// socket also admits alone.
	UID uint32
}

var _ Authenticator = LocalOwner{}

// Authenticate returns ctx with the owner's identity, or an error when the
// call did not come from the owner through the socket.
func (o LocalOwner) Authenticate(ctx context.Context, _ string) (context.Context, error) {
	p, ok := peer.FromContext(ctx)
	if !ok {
		return nil, errors.New("local owner: the call has no peer")
	}
	lp, ok := local.PeerOf(p.Addr)
	if !ok {
		return nil, errors.New("local owner: the call did not come through the socket")
	}
	// The socket admits only the owner already; this is the second wall.
	if lp.UID != o.UID {
		return nil, errors.New("local owner: the call came from another user")
	}
	name := "uid=" + strconv.FormatUint(uint64(lp.UID), 10)
	return role.NewContext(ctx, role.LocalOwner(name)), nil
}
