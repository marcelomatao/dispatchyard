package httptransport

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/agentsession"
)

// The agents page lists a customer's agents with their live sessions, and
// each session with what it last said it was doing, as text.
func TestAgentsPage(t *testing.T) {
	w := newWorld(t)
	w.register(t, "local", "build-bot", "nightly")
	lead := w.register(t, "local", "lead-bot", "triage")
	w.register(t, "acme", "acme-bot", "")
	w.clock.Advance(time.Minute)
	doing := `fixing <script>alert(1)</script> see https://evil.example/x`
	if _, err := w.sessions.Heartbeat(t.Context(), agentsession.Agent{Customer: "local", Name: "lead-bot", Owner: "ana"},
		lead, doing); err != nil {
		t.Fatal(err)
	}

	p := w.okPage(t, aViewerNow, "/board/agents?customer=local")
	var agents []string
	for _, tr := range p.all("tr") {
		if name, ok := strings.CutPrefix(attr(tr, "id"), "agent-"); ok {
			agents = append(agents, name+": "+textOf(tr))
		}
	}
	if want := []string{"build-bot: build-bot ana 1 0", "lead-bot: lead-bot ana 1 0"}; !slices.Equal(agents, want) {
		t.Errorf("agents = %q, want %q", agents, want)
	}
	sessions := p.byID("sessions")
	if sessions == nil {
		t.Fatalf("no sessions table:\n%s", p.text())
	}
	text := textOf(sessions)
	for _, want := range []string{"nightly", "triage", doing, "2026-12-18 09:01 UTC"} {
		if !strings.Contains(text, want) {
			t.Errorf("the sessions do not show %q: %s", want, text)
		}
	}
	if strings.Contains(p.text(), "acme-bot") {
		t.Error("the page shows another customer's agent")
	}
	for _, a := range p.all("a") {
		if strings.Contains(attr(a, "href"), "evil.example") {
			t.Errorf("what a session is doing became a link to %q", attr(a, "href"))
		}
	}
	if rec := serveWeb(t, aViewerNow, http.MethodGet, "/board/agents?customer=local", nil); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("a broker with no log = %d, want 503", rec.Code)
	}
	if rec := w.get(t, aViewerNow, "/board/agents?customer=nobody"); rec.Code != http.StatusNotFound {
		t.Errorf("an unknown customer = %d, want 404", rec.Code)
	}
}
