package answer

import (
	"bytes"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/sealing"
)

func newKeyring(t *testing.T) *sealing.Keyring {
	t.Helper()
	m, err := sealing.GenerateMasterKey(filepath.Join(t.TempDir(), "master.key"))
	if err != nil {
		t.Fatal(err)
	}
	return sealing.NewKeyring(m, sealing.NewMemoryKeyStore())
}

func mustRecord(t *testing.T, k *sealing.Keyring, a Answer, reason string) eventlog.Event {
	t.Helper()
	e, err := Record(t.Context(), k, a, reason)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func TestRecordMakesTheEvent(t *testing.T) {
	k := newKeyring(t)
	a := mustSign(t, testSigner(t), testRequest(), testNow)
	e := mustRecord(t, k, a, "the tests passed")
	if err := e.Validate(); err != nil {
		t.Fatal(err)
	}
	if e.Type != RecordedType || RecordedType != "dev.dispatchyard.answer.recorded" ||
		e.Subject != "blk_1" || e.Customer != "acme" || !e.Time.Equal(a.AnsweredAt) ||
		e.Actor != "person:ana@example.com" || e.SchemaVersion != 1 || !strings.HasPrefix(e.ID, "evt_") {
		t.Errorf("event %+v", e)
	}
	var data map[string]any
	if err := json.Unmarshal(e.Data, &data); err != nil {
		t.Fatal(err)
	}
	if data["signature"] != a.Wire().Signature {
		t.Error("the event does not hold the signature token")
	}
	got, err := Open(t.Context(), k, "acme", e)
	if err != nil {
		t.Fatal(err)
	}
	if !equalAnswers(got.Answer, a) || got.Reason != "the tests passed" {
		t.Errorf("Open = %+v, want %+v", got, a)
	}
	if err := Verify(got.Answer, testBlocker(), testNow, testKeys(t)); err != nil {
		t.Errorf("the opened answer does not verify: %v", err)
	}
}

// The option, the text and the reason are sealed; the clear data holds none.
func TestRecordSealsTheAnswersText(t *testing.T) {
	req := testRequest()
	req.Blocker.Options = []string{"OPTION-TEXT", "no"}
	req.Option, req.Text = "OPTION-TEXT", "ANSWER-TEXT"
	a := mustSign(t, testSigner(t), req, testNow)
	e := mustRecord(t, newKeyring(t), a, "REASON-TEXT and password=hunter2-correct-horse")
	for _, s := range []string{"OPTION-TEXT", "ANSWER-TEXT", "REASON-TEXT", "hunter2"} {
		if bytes.Contains(e.Data, []byte(s)) {
			t.Errorf("the event's data holds %q in clear", s)
		}
	}
}

func TestRecordMasksTheReason(t *testing.T) {
	k := newKeyring(t)
	e := mustRecord(t, k, mustSign(t, testSigner(t), testRequest(), testNow), "password=hunter2-correct-horse")
	got, err := Open(t.Context(), k, "acme", e)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(got.Reason, "hunter2") {
		t.Errorf("the reason holds the secret: %q", got.Reason)
	}
}

func TestRecordRefuses(t *testing.T) {
	good := mustSign(t, testSigner(t), testRequest(), testNow)
	tests := map[string]struct {
		answer Answer
		reason string
	}{
		"an unsigned answer":  {func() Answer { a := good; a.Signature = nil; return a }(), ""},
		"a reason too long":   {good, strings.Repeat("r", MaxReasonLen+1)},
		"a reason not UTF-8":  {good, "\xff"},
		"no option nor text":  {func() Answer { a := good; a.Option, a.Text = "", ""; return a }(), ""},
		"an unknown key form": {func() Answer { a := good; a.KeyID = "key"; return a }(), ""},
	}
	for name, tc := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := Record(t.Context(), newKeyring(t), tc.answer, tc.reason); !errors.Is(err, ErrInvalid) {
				t.Errorf("Record: %v, want ErrInvalid", err)
			}
		})
	}
}

func TestOpenRefuses(t *testing.T) {
	k := newKeyring(t)
	a := mustSign(t, testSigner(t), testRequest(), testNow)
	e := mustRecord(t, k, a, "")
	if _, err := Open(t.Context(), k, "globex", e); !errors.Is(err, ErrForbidden) {
		t.Errorf("Open for another customer: %v, want ErrForbidden", err)
	}
	if _, err := Open(t.Context(), k, "", e); !errors.Is(err, ErrForbidden) {
		t.Errorf("Open for no customer: %v, want ErrForbidden", err)
	}
	other := testRequest()
	other.Blocker.ID = "blk_2"
	e2 := mustRecord(t, k, mustSign(t, testSigner(t), other, testNow), "")
	changes := map[string]func(*eventlog.Event){
		"another type":    func(e *eventlog.Event) { e.Type = blocker.RaisedType },
		"another version": func(e *eventlog.Event) { e.SchemaVersion = 2 },
		"another subject": func(e *eventlog.Event) { e.Subject = "blk_2" },
		"data not JSON":   func(e *eventlog.Event) { e.Data = []byte("{") },
		"sealed part of another answer": func(e *eventlog.Event) {
			var d, d2 map[string]any
			_ = json.Unmarshal(e.Data, &d)
			_ = json.Unmarshal(e2.Data, &d2)
			d["sealed"] = d2["sealed"]
			e.Data, _ = json.Marshal(d)
		},
		"the token of another answer": func(e *eventlog.Event) {
			var d, d2 map[string]any
			_ = json.Unmarshal(e.Data, &d)
			_ = json.Unmarshal(e2.Data, &d2)
			d["signature"] = d2["signature"]
			e.Data, _ = json.Marshal(d)
		},
	}
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			bad := e
			change(&bad)
			if _, err := Open(t.Context(), k, "acme", bad); err == nil {
				t.Error("Open accepted it")
			}
		})
	}
}

// Destroying the customer's key makes the answer's text unreadable.
func TestOpenAfterTheKeyIsDestroyed(t *testing.T) {
	k := newKeyring(t)
	e := mustRecord(t, k, mustSign(t, testSigner(t), testRequest(), testNow), "")
	if err := k.DestroyKey(t.Context(), "acme"); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(t.Context(), k, "acme", e); !errors.Is(err, sealing.ErrKeyDestroyed) {
		t.Errorf("Open: %v, want sealing.ErrKeyDestroyed", err)
	}
}
