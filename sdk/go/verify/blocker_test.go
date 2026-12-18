package verify

import (
	"encoding/hex"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The fingerprint input of the vectors' first case, as SPEC.md's test
// vectors give it.
func TestFingerprintInputIsTheVectors(t *testing.T) {
	data, err := os.ReadFile(filepath.FromSlash("../../../internal/blocker/answer/testdata/vectors.json"))
	if err != nil {
		t.Fatal(err)
	}
	var v struct {
		Debug struct {
			Case             string `json:"case"`
			FingerprintInput string `json:"fingerprint_input_hex"`
		} `json:"debug"`
	}
	if err := json.Unmarshal(data, &v); err != nil {
		t.Fatal(err)
	}
	var c *fixtureCase
	for _, fc := range readFixtures(t).Cases {
		if fc.Name == v.Debug.Case {
			c = &fc
			break
		}
	}
	if c == nil {
		t.Fatalf("no fixture is the vectors' debug case %q", v.Debug.Case)
	}
	seen, err := c.Blocker.check()
	if err != nil {
		t.Fatal(err)
	}
	if got := hex.EncodeToString(c.Blocker.fingerprintInput(c.BlockerID, seen)); got != v.Debug.FingerprintInput {
		t.Errorf("fingerprint input\n%s\nwant\n%s", got, v.Debug.FingerprintInput)
	}
}

// Every copy of a blocker in the fixtures has the fingerprint it gives,
// except those the fixtures say are not, which are refused for the reason
// they give.
func TestCheckBlockerOnTheFixtures(t *testing.T) {
	for _, c := range readFixtures(t).Cases {
		t.Run(c.Name, func(t *testing.T) {
			_, err := CheckBlocker(c.BlockerID, c.Blocker)
			if !strings.HasPrefix(c.Name, "blocker copy: ") {
				if err != nil {
					t.Errorf("CheckBlocker: %v", err)
				}
				return
			}
			var e *Error
			if !errors.As(err, &e) || string(e.Reason) != c.Verdict {
				t.Errorf("CheckBlocker: %v, want %s", err, c.Verdict)
			}
		})
	}
}

func TestCheckBlockerRefusesEmptyOptions(t *testing.T) {
	c := readFixtures(t).Cases[0]
	c.Blocker.Options = []string{}
	if _, err := CheckBlocker(c.BlockerID, c.Blocker); !errors.Is(err, ErrMalformed) {
		t.Errorf("CheckBlocker with options []: %v, want ErrMalformed", err)
	}
}
