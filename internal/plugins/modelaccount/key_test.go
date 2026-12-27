package modelaccount

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/marcelomatao/dispatchyard/internal/plugins/modelaccount/fakes"
	"github.com/marcelomatao/dispatchyard/internal/plugins/openbao"
)

// slowly has the models of f answer only once the test says so: started gets
// a value for each call that waits, and each value sent to answer ends one.
func slowly(f *fakes.Services) (started chan string, answer chan fakes.Answer) {
	started, answer = make(chan string), make(chan fakes.Answer)
	f.Answers(func(r fakes.Request) fakes.Answer { started <- r.Key; return <-answer })
	return started, answer
}

// ended checks that the engine's keys that ended are want.
func ended(t *testing.T, f *fakes.Services, when string, want ...string) {
	t.Helper()
	if _, revoked := f.Keys(); !slices.Equal(revoked, want) {
		t.Errorf("%s: ended %v, want %v", when, revoked, want)
	}
}

// A key that is replaced while a call uses it is ended once that call is
// over, and not before.
func TestAKeyEndsWithItsLastCall(t *testing.T) {
	p, f, at := newPlugin(t)
	started, answer := slowly(f)
	over := make(chan error)
	call := func(tokens uint32) {
		r := request("claude", "claude-small")
		r.MaxOutputTokens = tokens
		go func() { _, err := p.Complete(t.Context(), r); over <- err }()
	}
	finish := func(a fakes.Answer, want codes.Code) {
		t.Helper()
		answer <- a
		if err := <-over; status.Code(err) != want {
			t.Errorf("a call ended with %v, want %v", err, want)
		}
	}
	good := fakes.Answer{Text: "{}"}
	call(500)
	if key := <-started; key != "made-key-1" {
		t.Errorf("the first call used %s", key)
	}
	*at = at.Add(5 * time.Minute) // enough for a short call, not for a long one
	call(500)
	if key := <-started; key != "made-key-1" {
		t.Errorf("a short call used %s", key)
	}
	call(maxOutTokens)
	if key := <-started; key != "made-key-2" {
		t.Errorf("a long call used %s", key)
	}
	ended(t, f, "two calls use the first key")
	finish(good, codes.OK)
	finish(good, codes.OK)
	finish(good, codes.OK)
	ended(t, f, "all calls are over", "made-key-1")

	// The same goes for one that the provider refused.
	call(500)
	call(500)
	if a, b := <-started, <-started; a != "made-key-2" || b != a {
		t.Errorf("two calls used %s and %s", a, b)
	}
	finish(fakes.Answer{Status: http.StatusUnauthorized}, codes.FailedPrecondition)
	ended(t, f, "one call still uses the refused key", "made-key-1")
	finish(good, codes.OK)
	ended(t, f, "none uses the refused key", "made-key-1", "made-key-2")
}

// bao serves an engine's keys, each for holds, and has revoke answer for the
// end of one.
func bao(t *testing.T, holds time.Duration, revoke http.HandlerFunc) *openbao.Keys {
	t.Helper()
	var mu sync.Mutex
	n := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			revoke(w, r)
			return
		}
		mu.Lock()
		defer mu.Unlock()
		n++
		_, _ = fmt.Fprintf(w, `{"lease_id":"x/creds/y/%d","lease_duration":%d,"data":{"value":"k%d"}}`, n, int(holds.Seconds()), n)
	}))
	t.Cleanup(srv.Close)
	keys, err := openbao.NewKeys(srv.URL, "t")
	if err != nil {
		t.Fatal(err)
	}
	return keys
}

// A key that holds for less than a call may take serves the call it was read
// for alone.
func TestAShortKeyServesOneCall(t *testing.T) {
	var mu sync.Mutex
	var revoked []string
	s := keySource{path: "x/creds/y", field: "value", keys: bao(t, time.Minute, func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		revoked = append(revoked, r.URL.Path[strings.LastIndex(r.URL.Path, "/")+1:])
	})}
	first, err := s.get(t.Context(), now, time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.get(t.Context(), now, time.Minute)
	if err != nil || first.Value != "k1" || second.Value != "k2" || len(revoked) != 0 {
		t.Fatalf("two calls got %+v and %+v, %v, and %v ended", first, second, err, revoked)
	}
	s.done(t.Context(), first, false)
	if !slices.Equal(revoked, []string{"1"}) {
		t.Errorf("after the first call: %v ended", revoked)
	}
	s.done(t.Context(), second, false)
	s.close(t.Context())
	if !slices.Equal(revoked, []string{"1", "2"}) {
		t.Errorf("after the close: %v ended", revoked)
	}
	if k, err := s.get(t.Context(), now, time.Minute); err == nil {
		t.Errorf("after the close it gave %+v", k)
	}
	if !slices.Equal(revoked, []string{"1", "2", "3"}) {
		t.Errorf("after the last: %v ended", revoked)
	}
}

// Close ends the accounts' keys at the same time, those in use too, and does
// not wait longer than its context.
func TestCloseEndsWithItsContext(t *testing.T) {
	both, release := make(chan struct{}, 2), make(chan struct{})
	keys := bao(t, time.Hour, func(_ http.ResponseWriter, r *http.Request) {
		both <- struct{}{}
		select {
		case <-release:
		case <-r.Context().Done():
		}
	})
	defer close(release)
	p := New()
	p.accounts = map[string]*account{}
	for _, name := range []string{"a", "b"} {
		a := &account{key: keySource{keys: keys, path: "x/creds/y", field: "value"}}
		if _, err := a.key.get(t.Context(), now, time.Minute); err != nil {
			t.Fatal(err)
		}
		p.accounts[name] = a
	}
	ctx, cancel := context.WithCancel(t.Context())
	closed := make(chan struct{})
	go func() { defer close(closed); p.Close(ctx) }()
	for range 2 {
		select {
		case <-both:
		case <-time.After(10 * time.Second):
			t.Fatal("it ends one key after the other")
		}
	}
	cancel()
	select {
	case <-closed:
	case <-time.After(revokeTimeout / 2):
		t.Fatal("Close goes on after its context")
	}
}
