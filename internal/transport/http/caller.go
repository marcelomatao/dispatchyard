package httptransport

import (
	"context"
	"net"
	"net/http"

	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/peer"

	"github.com/marcelomatao/dispatchyard/internal/identity/role"
	grpctransport "github.com/marcelomatao/dispatchyard/internal/transport/grpc"
)

// Caller names the caller of an HTTP request the way the admin API names
// the caller of a call, so both are signed in alike: Auth reads the
// request's Authorization headers as the call's "authorization" metadata,
// which grpctransport.Bearer checks, and the connection's peer, which
// grpctransport.LocalOwner checks, when Peer can say what it is. A browser's
// sign-in cookie is never read.
type Caller struct {
	// Auth names the caller. Nil refuses every request.
	Auth grpctransport.Authenticator
	// Peer returns the address of the connection a request came over.
	// Nil, or false, gives the authenticator no peer.
	Peer func(*http.Request) (net.Addr, bool)
}

// Require serves next to the requests whose caller c names, with their
// role.Identity in the request's context, when their roles allow p. It
// answers 401, with WWW-Authenticate: Bearer, a request whose caller it
// cannot name, and 403 one whose roles do not allow p. route names the
// request to the authenticator, as a method names a call.
func (c Caller) Require(route string, p role.Permission, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx, ok := c.identify(r.Context(), r, route)
		if !ok {
			w.Header().Set("WWW-Authenticate", "Bearer")
			plainError(w, "sign-in required", http.StatusUnauthorized)
			return
		}
		id, _ := role.FromContext(ctx)
		id, allowed := narrowed(r, id, p)
		if !allowed {
			plainError(w, "permission denied", http.StatusForbidden)
			return
		}
		next.ServeHTTP(w, r.WithContext(role.NewContext(ctx, id)))
	})
}

// identify returns ctx, r's context, holding r's caller's identity, and
// false when c cannot name one. The authenticator's reason is not passed
// on, as on the admin API.
func (c Caller) identify(ctx context.Context, r *http.Request, route string) (context.Context, bool) {
	if c.Auth == nil {
		return nil, false
	}
	if vals := r.Header.Values("Authorization"); len(vals) > 0 {
		ctx = metadata.NewIncomingContext(ctx, metadata.MD{"authorization": vals})
	}
	if c.Peer != nil {
		if addr, ok := c.Peer(r); ok {
			ctx = peer.NewContext(ctx, &peer.Peer{Addr: addr})
		}
	}
	ctx, err := c.Auth.Authenticate(ctx, route)
	if err != nil || ctx == nil {
		return nil, false
	}
	if _, ok := role.FromContext(ctx); !ok {
		return nil, false
	}
	return ctx, true
}
