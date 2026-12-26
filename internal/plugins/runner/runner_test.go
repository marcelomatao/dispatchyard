package runner

import (
	"crypto/ed25519"
	"crypto/rand"
	"encoding/base64"
	"strings"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/durationpb"

	runnerv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/runner/v1"
	"github.com/marcelomatao/dispatchyard/internal/stepsign"
)

func TestCheckRefusesARequestThatCannotRun(t *testing.T) {
	ok := &runnerv1.RunRequest{LeaseId: "l_01", Machine: "builder-1", Argv: []string{"make"}}
	if err := Check(ok); err != nil {
		t.Fatalf("Check(%v) = %v", ok, err)
	}
	for name, r := range map[string]*runnerv1.RunRequest{
		"no lease":     {Machine: "builder-1", Argv: []string{"make"}},
		"a path":       {LeaseId: "../x", Machine: "builder-1", Argv: []string{"make"}},
		"a unit name":  {LeaseId: "l.scope", Machine: "builder-1", Argv: []string{"make"}},
		"too long":     {LeaseId: "l_0123456789012345678901234567890123456789", Machine: "m", Argv: []string{"make"}},
		"no machine":   {LeaseId: "l_01", Argv: []string{"make"}},
		"no program":   {LeaseId: "l_01", Machine: "builder-1"},
		"an empty one": {LeaseId: "l_01", Machine: "builder-1", Argv: []string{""}},
		"an option":    {LeaseId: "l_01", Machine: "builder-1", Argv: []string{"-a", "x", "make"}},
		"a NUL":        {LeaseId: "l_01", Machine: "builder-1", Argv: []string{"echo", "a\x00b"}},
		"too big":      {LeaseId: "l_01", Machine: "builder-1", Argv: []string{"echo", strings.Repeat("x", MaxArgv)}},
	} {
		if err := Check(r); status.Code(err) != codes.InvalidArgument {
			t.Errorf("%s: Check = %v, want InvalidArgument", name, err)
		}
	}
}

func TestSigned(t *testing.T) {
	pub, key, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	c, err := stepsign.NewChecker("acme="+base64.StdEncoding.EncodeToString(pub), nil)
	if err != nil {
		t.Fatal(err)
	}
	r := &runnerv1.RunRequest{LeaseId: "l_01", Customer: "acme", Machine: "builder-1", Argv: []string{"make"}}
	if _, err := Signed(c, r); status.Code(err) != codes.PermissionDenied {
		t.Errorf("an unsigned step: %v, want PermissionDenied", err)
	}
	s := stepsign.Sign(key, stepsign.Step{Lease: "l_01", Machine: "builder-1", Argv: r.GetArgv()}, time.Now())
	r.Signature = &runnerv1.StepSignature{SignedAtUnixNano: s.At.UnixNano(), Ed25519: s.Sig}
	if mark, err := Signed(c, r); err != nil || mark != s.Mark() {
		t.Errorf("a signed step: %q, %v", mark, err)
	}
	none, err := stepsign.NewChecker(stepsign.Unsigned, nil)
	if err != nil {
		t.Fatal(err)
	}
	if mark, err := Signed(none, r); err != nil || mark != "" {
		t.Errorf("where steps need no signature: %q, %v; want no mark", mark, err)
	}
}

func TestStepsRunOneStepALease(t *testing.T) {
	var s Steps
	var stopped time.Duration
	done, err := s.Begin("l_01", func(g time.Duration) { stopped = g })
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Begin("l_01", func(time.Duration) {}); status.Code(err) != codes.AlreadyExists {
		t.Errorf("a second step under the lease: %v, want AlreadyExists", err)
	}
	if err := s.Stop("l_02", time.Second); status.Code(err) != codes.NotFound {
		t.Errorf("Stop of a lease with no step: %v, want NotFound", err)
	}
	if err := s.Stop("l_01", Grace(&runnerv1.StopRequest{})); err != nil || stopped != DefaultGrace {
		t.Errorf("Stop = %v, stopped with grace %v, want %v", err, stopped, DefaultGrace)
	}
	if err := s.Stop("l_01", Grace(&runnerv1.StopRequest{Grace: durationpb.New(time.Millisecond)})); err != nil || stopped != DefaultGrace {
		t.Errorf("Stop at once = %v, stopped with grace %v, want %v", err, stopped, DefaultGrace)
	}
	if g := Grace(&runnerv1.StopRequest{Grace: durationpb.New(time.Minute)}); g != time.Minute {
		t.Errorf("Grace = %v, want a minute", g)
	}
	done()
	if _, err := s.Begin("l_01", func(time.Duration) {}); err != nil {
		t.Errorf("a step after the first ended: %v", err)
	}
}
