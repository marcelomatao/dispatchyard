package join

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

var (
	td = spiffeid.RequireTrustDomainFromString("dy.example.test")
	t0 = time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
)

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

func newCA(t *testing.T, td spiffeid.TrustDomain) *machine.CA {
	t.Helper()
	cert, key, err := machine.GenerateCA(td, t0, 365*24*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := machine.NewCA(td, cert, key)
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

func newService(t *testing.T) (*Service, *clock) {
	t.Helper()
	clk := &clock{now: t0}
	s, err := NewService(memory.New(), Options{CA: newCA(t, td), Clock: clk.Now})
	if err != nil {
		t.Fatal(err)
	}
	return s, clk
}

// A code names its customer and its machine, is shown once, and expires
// as the service says; a bad machine name makes none.
func TestMakeCode(t *testing.T) {
	s, _ := newService(t)
	code, expires, err := s.MakeCode(t.Context(), "acme", "user:ana", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(code, "dyj1.acme.") || len(code) != len("dyj1.acme.")+32 || !expires.Equal(t0.Add(DefaultCodeTTL)) {
		t.Errorf("code %q, expires %v", code, expires)
	}
	var got Code
	var ok bool
	if err := s.Read(t.Context(), "acme", func(v *View) { got, ok = v.Code(hash(code)) }); err != nil || !ok ||
		got.Machine != "builder-1" || got.Used {
		t.Errorf("the code as kept: %+v, %v, %v", got, ok, err)
	}
	if _, _, err := s.MakeCode(t.Context(), "acme", "user:ana", "has space"); !errors.Is(err, ErrInvalid) {
		t.Errorf("a bad machine name: %v, want ErrInvalid", err)
	}
	if _, err := NewService(memory.New(), Options{}); !errors.Is(err, ErrInvalid) {
		t.Errorf("a service with no CA: %v, want ErrInvalid", err)
	}
}
