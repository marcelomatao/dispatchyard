package agentsession

import (
	"bufio"
	"bytes"
	"os"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

// secret is one line of the masking corpus: its kind, a text that holds a
// fake secret, and the part of it that must not survive masking.
type secret struct{ kind, text, needle string }

func loadCorpus(t *testing.T) []secret {
	t.Helper()
	f, err := os.Open("../mask/testdata/corpus.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []secret
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		line := sc.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		fields := strings.Split(strings.ReplaceAll(line, `\n`, "\n"), "\t")
		if len(fields) != 3 {
			t.Fatalf("corpus line %q: want 3 fields", line)
		}
		out = append(out, secret{fields[0], fields[1], fields[2]})
	}
	if err := sc.Err(); err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatal("the corpus is empty")
	}
	return out
}

// checkMasked fails t when text, as Register or Heartbeat returned it,
// holds s's secret or lacks its marker, or when any event in the
// customer's log holds the secret.
func checkMasked(t *testing.T, store eventlog.Store, s secret, text string) {
	t.Helper()
	if strings.Contains(text, s.needle) {
		t.Errorf("the secret survived in %q", text)
	}
	if !strings.Contains(text, "[masked:"+s.kind+"]") {
		t.Errorf("no [masked:%s] marker in %q", s.kind, text)
	}
	events, err := store.Read(t.Context(), acme, 1, 1000)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range events {
		if bytes.Contains(e.Data, []byte(s.needle)) {
			t.Errorf("the %s event holds the secret: %s", e.Type, e.Data)
		}
	}
}

// An agent's label and what it says it is doing are text from the agent,
// stored in the log and shown on the board: a secret pasted into either is
// masked before it is stored, as a blocker's text is.
func TestRegisterAndHeartbeatMaskTheCorpus(t *testing.T) {
	for _, s := range loadCorpus(t) {
		t.Run(s.kind, func(t *testing.T) {
			store := memory.New()
			svc := newService(t, store, newFakeClock())
			label := "label"
			if utf8.RuneCountInString(s.text) <= MaxLabel {
				label = s.text
			}
			got, err := svc.Register(t.Context(), buildBot(), label)
			if err != nil {
				t.Fatalf("Register: %v", err)
			}
			if label == s.text {
				checkMasked(t, store, s, got.Label)
			}
			got, err = svc.Heartbeat(t.Context(), buildBot(), got.ID, s.text)
			if err != nil {
				t.Fatalf("Heartbeat: %v", err)
			}
			checkMasked(t, store, s, got.Doing)
		})
	}
}
