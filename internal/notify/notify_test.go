package notify

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"time"

	"google.golang.org/grpc"

	notifierv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/notifier/v1"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
)

type fakeClient struct {
	mu   sync.Mutex
	got  []*notifierv1.NotifyRequest
	fail bool
}

func (f *fakeClient) Notify(_ context.Context, r *notifierv1.NotifyRequest, _ ...grpc.CallOption) (*notifierv1.NotifyResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.got = append(f.got, r)
	if f.fail {
		return nil, errors.New("slack: channel_not_found")
	}
	return &notifierv1.NotifyResponse{}, nil
}

func blockerAt(level blocker.Level) blocker.Blocker {
	return blocker.Blocker{ID: "b 1", Customer: "acme", Level: level, Question: "Ship it?", HoldsUp: "the release",
		Deadline: time.Date(2026, 12, 24, 15, 0, 0, 0, time.UTC),
		Evidence: []blocker.Evidence{{Text: "EVIDENCE-TEXT", Source: "EVIDENCE-SOURCE"}}}
}

// Only a blocker that needs a person is sent on, with its question, its
// deadline and its link, and never its evidence.
func TestRaisedSendsWhatNeedsAPerson(t *testing.T) {
	f := &fakeClient{}
	n := New(f, "https://dy.example.com/", nil)
	for _, l := range []blocker.Level{blocker.LevelA, blocker.LevelB, blocker.LevelC} {
		n.Raised(t.Context(), blockerAt(l))
	}
	n.Raised(t.Context(), blockerAt(blocker.LevelD))
	n.Wait()
	if len(f.got) != 1 {
		t.Fatalf("sent %d notices, want 1", len(f.got))
	}
	r := f.got[0]
	if r.GetBlockerId() != "b 1" || r.GetCustomer() != "acme" || r.GetLevel() != "D" || r.GetQuestion() != "Ship it?" ||
		!r.GetDeadline().AsTime().Equal(blockerAt(blocker.LevelD).Deadline) ||
		r.GetLink() != "https://dy.example.com/board/blockers/b%201?customer=acme" {
		t.Errorf("sent %v", r)
	}
	if s := r.String(); strings.Contains(s, "EVIDENCE") || strings.Contains(s, "the release") {
		t.Errorf("the notice holds more than the question: %v", r)
	}
}

func TestRaisedWithNoPublicURLSendsNoLink(t *testing.T) {
	f := &fakeClient{}
	n := New(f, "", nil)
	n.Raised(t.Context(), blockerAt(blocker.LevelD))
	n.Wait()
	if len(f.got) != 1 || f.got[0].GetLink() != "" {
		t.Errorf("sent %v", f.got)
	}
}

// A notice that fails is logged by the blocker's id, without its text.
func TestRaisedLogsAFailure(t *testing.T) {
	var log bytes.Buffer
	n := New(&fakeClient{fail: true}, "", slog.New(slog.NewTextHandler(&log, nil)))
	n.Raised(t.Context(), blockerAt(blocker.LevelD))
	n.Wait()
	if !strings.Contains(log.String(), `blocker="b 1"`) || strings.Contains(log.String(), "Ship it") {
		t.Errorf("log:\n%s", log.String())
	}
}
