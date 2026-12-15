package grpctransport

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
)

type ctxKey struct{}

// fakeAuth records the method it saw and answers with err, or with a context
// that carries "caller".
type fakeAuth struct {
	err    error
	method string
}

func (f *fakeAuth) Authenticate(ctx context.Context, method string) (context.Context, error) {
	f.method = method
	if f.err != nil {
		return nil, f.err
	}
	return context.WithValue(ctx, ctxKey{}, "caller"), nil
}

func TestUnaryAuthInterceptor(t *testing.T) {
	const method = "/dispatchyard.admin.v1.AdminService/Health"
	tests := []struct {
		name     string
		err      error
		wantCode codes.Code
		wantCall bool
	}{
		{name: "allowed", wantCode: codes.OK, wantCall: true},
		{name: "refused", err: errors.New("no token"), wantCode: codes.Unauthenticated},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			auth := &fakeAuth{err: tt.err}
			called := false
			handler := func(ctx context.Context, _ any) (any, error) {
				called = true
				if ctx.Value(ctxKey{}) != "caller" {
					t.Error("the handler did not get the authenticator's context")
				}
				return "reply", nil
			}
			info := &grpc.UnaryServerInfo{FullMethod: method}
			reply, err := UnaryAuthInterceptor(auth)(t.Context(), "req", info, handler)
			if code := status.Code(err); code != tt.wantCode {
				t.Fatalf("code %v, want %v (err %v)", code, tt.wantCode, err)
			}
			if called != tt.wantCall {
				t.Errorf("handler called %v, want %v", called, tt.wantCall)
			}
			if auth.method != method {
				t.Errorf("authenticator saw method %q, want %q", auth.method, method)
			}
			if tt.wantCall && reply != "reply" {
				t.Errorf("reply %v, want the handler's", reply)
			}
		})
	}
}

// The refusal does not pass the authenticator's reason on to the client.
func TestUnaryAuthInterceptorHidesReason(t *testing.T) {
	auth := &fakeAuth{err: errors.New("token for tenant 42 expired")}
	info := &grpc.UnaryServerInfo{FullMethod: "/x/Y"}
	_, err := UnaryAuthInterceptor(auth)(t.Context(), nil, info,
		func(context.Context, any) (any, error) { return nil, nil })
	if msg := status.Convert(err).Message(); msg != "sign-in required" {
		t.Errorf("message %q, want %q", msg, "sign-in required")
	}
}

type fakeStream struct {
	grpc.ServerStream
	ctx context.Context
}

func (s fakeStream) Context() context.Context { return s.ctx }

func TestStreamAuthInterceptor(t *testing.T) {
	tests := []struct {
		name     string
		err      error
		wantCode codes.Code
		wantCall bool
	}{
		{name: "allowed", wantCode: codes.OK, wantCall: true},
		{name: "refused", err: errors.New("no token"), wantCode: codes.Unauthenticated},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			handler := func(_ any, ss grpc.ServerStream) error {
				called = true
				if ss.Context().Value(ctxKey{}) != "caller" {
					t.Error("the stream does not carry the authenticator's context")
				}
				return nil
			}
			info := &grpc.StreamServerInfo{FullMethod: "/x/Stream"}
			err := StreamAuthInterceptor(&fakeAuth{err: tt.err})(nil,
				fakeStream{ctx: t.Context()}, info, handler)
			if code := status.Code(err); code != tt.wantCode {
				t.Fatalf("code %v, want %v", code, tt.wantCode)
			}
			if called != tt.wantCall {
				t.Errorf("handler called %v, want %v", called, tt.wantCall)
			}
		})
	}
}

func TestAllowAllUntilSignIn(t *testing.T) {
	ctx := context.WithValue(t.Context(), ctxKey{}, "kept")
	got, err := AllowAllUntilSignIn{}.Authenticate(ctx, "/x/Y")
	if err != nil || got.Value(ctxKey{}) != "kept" {
		t.Errorf("got (%v, %v), want the same context and no error", got, err)
	}
}
