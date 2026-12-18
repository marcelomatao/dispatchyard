package grpctransport

import (
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"

	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
)

// pipeBytes is the buffer of Pipe's in-memory connections.
const pipeBytes = 1 << 20

// ServeHTTP answers a gRPC call that an HTTP/2 server hands it, so the
// admin API can share an HTTPS listener with other handlers: route to it
// the requests that are HTTP/2 with a content type of application/grpc.
// The call passes the same interceptors as one on Serve.
func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) { s.grpc.ServeHTTP(w, r) }

// Pipe serves s on an in-memory listener and returns a connection to it,
// for a JSON gateway in the same process: its calls pass the same
// interceptors as any other, and no socket is opened. Serving stops at
// Shutdown, after which done yields what Serve returned.
func (s *Server) Pipe(opts ...grpc.DialOption) (conn *grpc.ClientConn, done <-chan error, err error) {
	lis := bufconn.Listen(pipeBytes)
	opts = append([]grpc.DialOption{
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		// The connection never leaves the process.
		grpc.WithTransportCredentials(insecure.NewCredentials()),
	}, opts...)
	conn, err = grpc.NewClient("passthrough:///in-memory", opts...)
	if err != nil {
		return nil, nil, errors.Join(fmt.Errorf("connect to the in-memory listener: %w", err), lis.Close())
	}
	served := make(chan error, 1)
	go func() { served <- s.Serve(lis) }()
	return conn, served, nil
}
