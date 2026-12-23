package machine

import (
	"errors"
	"testing"

	"github.com/spiffe/go-spiffe/v2/spiffeid"
)

func TestIDAndParse(t *testing.T) {
	td := spiffeid.RequireTrustDomainFromString("dy.example.test")
	id, err := ID(td, "acme", "builder-1")
	if err != nil || id.String() != "spiffe://dy.example.test/customer/acme/machine/builder-1" {
		t.Fatalf("ID = %s, %v", id, err)
	}
	c, name, err := Parse(td, id)
	if err != nil || c != "acme" || name != "builder-1" {
		t.Errorf("Parse = %q, %q, %v", c, name, err)
	}
	for _, s := range []string{
		"spiffe://other.example.test/customer/acme/machine/builder-1", // another trust domain
		"spiffe://dy.example.test/customer/acme/agent/build-bot",      // not a machine
		"spiffe://dy.example.test/customer/acme/machine/b/extra",      // a longer path
		"spiffe://dy.example.test/machine/builder-1",                  // no customer
	} {
		if _, _, err := Parse(td, spiffeid.RequireFromString(s)); !errors.Is(err, ErrInvalid) {
			t.Errorf("Parse(%s): %v, want ErrInvalid", s, err)
		}
	}
	for _, name := range []string{"", ".", "..", "a/b", "has space", string(make([]byte, 64))} {
		if _, err := ID(td, "acme", name); !errors.Is(err, ErrInvalid) {
			t.Errorf("ID with name %q: %v, want ErrInvalid", name, err)
		}
	}
}
