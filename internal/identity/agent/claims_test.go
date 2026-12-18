package agent

import (
	"slices"
	"testing"
)

func TestVerifyTellsTheClientByOrder(t *testing.T) {
	f := newVerifierFixture(t)
	now := f.clock.Now()
	tests := []struct {
		name   string
		claims map[string]any
		want   string
	}{
		{"client_id first", change(goodClaims(now), func(c map[string]any) {
			c["client_id"], c["azp"], c["sub"] = "a", "a", "user-7"
		}), "a"},
		{"azp when there is no client_id", change(goodClaims(now), func(c map[string]any) {
			delete(c, "client_id")
			c["azp"], c["sub"] = "b", "user-7"
		}), "b"},
		{"sub when there is neither", change(goodClaims(now), func(c map[string]any) {
			delete(c, "client_id")
			c["sub"] = "c"
		}), "c"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := f.v.verify(t.Context(), signToken(t, f.k1, "at+jwt", tc.claims))
			if err != nil {
				t.Fatal(err)
			}
			if got.clientID != tc.want {
				t.Errorf("clientID = %q, want %q", got.clientID, tc.want)
			}
		})
	}
}

func TestVerifyReadsScopes(t *testing.T) {
	f := newVerifierFixture(t)
	now := f.clock.Now()
	tests := []struct {
		name string
		set  func(map[string]any)
		want []string
	}{
		{"scope string", func(c map[string]any) { c["scope"] = "a  b" }, []string{"a", "b"}},
		{"scp string", func(c map[string]any) { delete(c, "scope"); c["scp"] = "a b" }, []string{"a", "b"}},
		{"scp list", func(c map[string]any) { delete(c, "scope"); c["scp"] = []string{"a", "b"} }, []string{"a", "b"}},
		{"none", func(c map[string]any) { delete(c, "scope") }, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := f.v.verify(t.Context(), signToken(t, f.k1, "at+jwt", change(goodClaims(now), tc.set)))
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got.scopes, tc.want) {
				t.Errorf("scopes = %q, want %q", got.scopes, tc.want)
			}
		})
	}
}
