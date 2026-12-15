package grpctransport

import (
	"context"

	"go.opentelemetry.io/otel/propagation"
	"google.golang.org/grpc"
	"google.golang.org/grpc/metadata"
	"google.golang.org/grpc/status"

	"github.com/marcelomatao/dispatchyard/internal/observe"
)

// transport names gRPC in request metrics, spans and logs.
const transport = "grpc"

// propagator carries trace context in a call's metadata, as W3C traceparent
// and tracestate.
var propagator = propagation.TraceContext{}

// UnaryObserveInterceptor records each unary call with r: a span that joins
// any trace the caller sent, a log line and a count, by full method name and
// status code. It goes first in the chain, so calls that sign-in refuses are
// recorded too. Request and response messages are never recorded.
func UnaryObserveInterceptor(r *observe.Requests) grpc.UnaryServerInterceptor {
	return func(ctx context.Context, req any, info *grpc.UnaryServerInfo,
		handler grpc.UnaryHandler,
	) (any, error) {
		ctx, rec := r.Start(incomingTrace(ctx), transport, info.FullMethod)
		resp, err := handler(ctx, req)
		rec.End(ctx, info.FullMethod, status.Code(err).String(), err)
		return resp, err
	}
}

// StreamObserveInterceptor does for streaming calls what
// UnaryObserveInterceptor does for unary ones; the whole stream is one
// request.
//
//nolint:contextcheck // a streaming call's context comes from its stream, not a parameter
func StreamObserveInterceptor(r *observe.Requests) grpc.StreamServerInterceptor {
	return func(srv any, ss grpc.ServerStream, info *grpc.StreamServerInfo,
		handler grpc.StreamHandler,
	) error {
		ctx, rec := r.Start(incomingTrace(ss.Context()), transport, info.FullMethod)
		err := handler(srv, contextStream{ServerStream: ss, ctx: ctx})
		rec.End(ctx, info.FullMethod, status.Code(err).String(), err)
		return err
	}
}

// UnaryTraceClientInterceptor sends the span in a call's context to the
// server in the call's metadata, so the server's span joins its trace.
func UnaryTraceClientInterceptor() grpc.UnaryClientInterceptor {
	return func(ctx context.Context, method string, req, reply any, cc *grpc.ClientConn,
		invoker grpc.UnaryInvoker, opts ...grpc.CallOption,
	) error {
		return invoker(outgoingTrace(ctx), method, req, reply, cc, opts...)
	}
}

// StreamTraceClientInterceptor does for streaming calls what
// UnaryTraceClientInterceptor does for unary ones.
func StreamTraceClientInterceptor() grpc.StreamClientInterceptor {
	return func(ctx context.Context, desc *grpc.StreamDesc, cc *grpc.ClientConn, method string,
		streamer grpc.Streamer, opts ...grpc.CallOption,
	) (grpc.ClientStream, error) {
		return streamer(outgoingTrace(ctx), desc, cc, method, opts...)
	}
}

// incomingTrace returns ctx with the remote span the caller sent, if any.
func incomingTrace(ctx context.Context) context.Context {
	md, _ := metadata.FromIncomingContext(ctx)
	return propagator.Extract(ctx, metadataCarrier(md))
}

// outgoingTrace returns ctx with its span written into a copy of its
// outgoing metadata.
func outgoingTrace(ctx context.Context) context.Context {
	md, _ := metadata.FromOutgoingContext(ctx)
	md = md.Copy()
	propagator.Inject(ctx, metadataCarrier(md))
	return metadata.NewOutgoingContext(ctx, md)
}

// metadataCarrier lets the propagator read and write gRPC metadata.
type metadataCarrier metadata.MD

var _ propagation.TextMapCarrier = metadataCarrier(nil)

// Get returns the first value of key.
func (c metadataCarrier) Get(key string) string {
	if v := metadata.MD(c).Get(key); len(v) > 0 {
		return v[0]
	}
	return ""
}

// Set replaces the values of key with value.
func (c metadataCarrier) Set(key, value string) { metadata.MD(c).Set(key, value) }

// Keys returns the metadata's keys.
func (c metadataCarrier) Keys() []string {
	keys := make([]string, 0, len(c))
	for k := range c {
		keys = append(keys, k)
	}
	return keys
}
