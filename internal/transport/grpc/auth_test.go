package grpctransport

import (
	"context"
	"errors"
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

type ctxKey struct{}

// fakeAuth records the method it saw and answers with err, or with a context
// that carries "caller" and, when named is set, the identity id.
type fakeAuth struct {
	err    error
	named  bool
	id     role.Identity
	method string
}

func (f *fakeAuth) Authenticate(ctx context.Context, method string) (context.Context, error) {
	f.method = method
	if f.err != nil {
		return nil, f.err
	}
	ctx = context.WithValue(ctx, ctxKey{}, "caller")
	if f.named {
		ctx = role.NewContext(ctx, f.id)
	}
	return ctx, nil
}

// as returns an authenticator that names every caller as id.
func as(id role.Identity) *fakeAuth { return &fakeAuth{named: true, id: id} }

var testPerms = Permissions{
	"/t.S/Public": role.Public,
	"/t.S/Read":   role.Read,
	"/t.S/Manage": role.Manage,
	"/t.S/Audit":  role.Audit,
}

func TestUnaryAuthInterceptor(t *testing.T) {
	viewer := role.NewIdentity("v", 0, role.Viewer)
	tests := []struct {
		name     string
		auth     *fakeAuth
		method   string
		wantCode codes.Code
		wantAuth bool // whether the authenticator was asked
	}{
		{name: "public, no sign-in asked", auth: &fakeAuth{err: errors.New("x")}, method: "/t.S/Public", wantCode: codes.OK},
		{name: "allowed", auth: as(viewer), method: "/t.S/Read", wantCode: codes.OK, wantAuth: true},
		{name: "refused by the authenticator", auth: &fakeAuth{err: errors.New("no token")}, method: "/t.S/Read",
			wantCode: codes.Unauthenticated, wantAuth: true},
		{name: "no identity", auth: &fakeAuth{}, method: "/t.S/Read", wantCode: codes.Unauthenticated, wantAuth: true},
		{name: "an identity with no role", auth: as(role.NewIdentity("n", 0)), method: "/t.S/Read",
			wantCode: codes.PermissionDenied, wantAuth: true},
		{name: "the wrong role", auth: as(viewer), method: "/t.S/Manage", wantCode: codes.PermissionDenied, wantAuth: true},
		{name: "admin may not audit", auth: as(role.NewIdentity("a", 0, role.Admin)), method: "/t.S/Audit",
			wantCode: codes.PermissionDenied, wantAuth: true},
		// A method with no entry is refused to everyone, before sign-in.
		{name: "a method with no permission", auth: as(role.NewIdentity("all", role.LevelD,
			role.Viewer, role.Operator, role.Admin, role.Auditor)), method: "/t.S/New", wantCode: codes.PermissionDenied},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			handler := func(ctx context.Context, _ any) (any, error) {
				called = true
				if tt.wantAuth && ctx.Value(ctxKey{}) != "caller" {
					t.Error("the handler did not get the authenticator's context")
				}
				return "reply", nil
			}
			info := &grpc.UnaryServerInfo{FullMethod: tt.method}
			reply, err := UnaryAuthInterceptor(tt.auth, testPerms)(t.Context(), "req", info, handler)
			if code := status.Code(err); code != tt.wantCode {
				t.Fatalf("code %v, want %v (err %v)", code, tt.wantCode, err)
			}
			if wantCall := tt.wantCode == codes.OK; called != wantCall {
				t.Errorf("handler called %v, want %v", called, wantCall)
			}
			if asked := tt.auth.method != ""; asked != tt.wantAuth {
				t.Errorf("authenticator asked %v, want %v", asked, tt.wantAuth)
			} else if asked && tt.auth.method != tt.method {
				t.Errorf("authenticator saw method %q, want %q", tt.auth.method, tt.method)
			}
			if called && reply != "reply" {
				t.Errorf("reply %v, want the handler's", reply)
			}
		})
	}
}

// A refusal passes on neither the authenticator's reason nor the role that
// was missing.
func TestUnaryAuthInterceptorHidesReason(t *testing.T) {
	run := func(auth Authenticator, method string) error {
		info := &grpc.UnaryServerInfo{FullMethod: method}
		_, err := UnaryAuthInterceptor(auth, testPerms)(t.Context(), nil, info,
			func(context.Context, any) (any, error) { return nil, nil })
		return err
	}
	if msg := status.Convert(run(&fakeAuth{err: errors.New("token for tenant 42 expired")}, "/t.S/Read")).Message(); msg != "sign-in required" {
		t.Errorf("message %q, want %q", msg, "sign-in required")
	}
	if msg := status.Convert(run(as(role.NewIdentity("v", 0, role.Viewer)), "/t.S/Manage")).Message(); msg != "permission denied" {
		t.Errorf("message %q, want %q", msg, "permission denied")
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
		auth     *fakeAuth
		method   string
		wantCode codes.Code
	}{
		{name: "allowed", auth: as(role.NewIdentity("v", 0, role.Viewer)), method: "/t.S/Read", wantCode: codes.OK},
		{name: "refused", auth: &fakeAuth{err: errors.New("no token")}, method: "/t.S/Read", wantCode: codes.Unauthenticated},
		{name: "denied", auth: as(role.NewIdentity("v", 0, role.Viewer)), method: "/t.S/Audit", wantCode: codes.PermissionDenied},
		{name: "public", auth: &fakeAuth{err: errors.New("x")}, method: "/t.S/Public", wantCode: codes.OK},
		{name: "no permission", auth: as(role.NewIdentity("v", 0, role.Viewer)), method: "/t.S/New", wantCode: codes.PermissionDenied},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			called := false
			handler := func(_ any, ss grpc.ServerStream) error {
				called = true
				if tt.method != "/t.S/Public" && ss.Context().Value(ctxKey{}) != "caller" {
					t.Error("the stream does not carry the authenticator's context")
				}
				return nil
			}
			info := &grpc.StreamServerInfo{FullMethod: tt.method}
			err := StreamAuthInterceptor(tt.auth, testPerms)(nil, fakeStream{ctx: t.Context()}, info, handler)
			if code := status.Code(err); code != tt.wantCode {
				t.Fatalf("code %v, want %v", code, tt.wantCode)
			}
			if called != (tt.wantCode == codes.OK) {
				t.Errorf("handler called %v", called)
			}
		})
	}
}
