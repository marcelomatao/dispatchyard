package httptransport

import (
	"bytes"
	"strings"
	"testing"

	"golang.org/x/net/html"
	"golang.org/x/net/html/atom"
)

// sectionHTML returns n as HTML, as the parser read it.
func sectionHTML(t *testing.T, n *html.Node) string {
	t.Helper()
	var b bytes.Buffer
	if err := html.Render(&b, n); err != nil {
		t.Fatal(err)
	}
	return b.String()
}

// fragmentNodes parses fragment as a browser parses HTML put in a
// <template>, and returns its top-level elements.
func fragmentNodes(t *testing.T, fragment string) []*html.Node {
	t.Helper()
	ctx := &html.Node{Type: html.ElementNode, Data: "template", DataAtom: atom.Template}
	nodes, err := html.ParseFragment(strings.NewReader(fragment), ctx)
	if err != nil {
		t.Fatalf("the fragment does not parse: %v\n%s", err, fragment)
	}
	var out []*html.Node
	for _, n := range nodes {
		if n.Type == html.ElementNode {
			out = append(out, n)
		}
	}
	return out
}

// Each part of a page the board updates live is a section with an id,
// and renders alone as it does in the page: what the live route sends is
// the page's own markup.
func TestBoardSectionsRenderAsInThePage(t *testing.T) {
	w := newWorld(t)
	s := w.register(t, "local", "build-bot", `label <b>bold</b>`)
	w.raise(t, "local", blockerInput(s, `Ship <img src=x onerror="alert(1)">?`))
	bd := newBoard(w.board)
	ctx := t.Context()

	blockers, err := bd.listBlockers(ctx, "local", stateOpen, 0)
	if err != nil {
		t.Fatal(err)
	}
	agents, err := bd.listAgents(ctx, "local")
	if err != nil {
		t.Fatal(err)
	}
	events, err := bd.listEvents(ctx, "local", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		target, page, section string
		data                  any
	}{
		{"/board/blockers?customer=local", "blockers", "blocker-list", blockers.page},
		{"/board/agents?customer=local", "agents", "agent-list", agents},
		{"/board/events?customer=local", "events", "event-list", events},
	} {
		t.Run(c.section, func(t *testing.T) {
			in := w.okPage(t, aViewerNow, c.target).byID(c.section)
			if in == nil {
				t.Fatalf("%s has no element %q", c.target, c.section)
			}
			fragment, err := renderSection(c.page, c.section, c.data)
			if err != nil {
				t.Fatal(err)
			}
			nodes := fragmentNodes(t, fragment)
			if len(nodes) != 1 {
				t.Fatalf("the fragment has %d elements, want the section alone:\n%s", len(nodes), fragment)
			}
			if got, want := sectionHTML(t, nodes[0]), sectionHTML(t, in); got != want {
				t.Errorf("the section alone:\n%s\nin the page:\n%s", got, want)
			}
			if strings.Contains(fragment, "<img") || strings.Contains(fragment, "<b>") {
				t.Errorf("the agent's text is markup in the fragment:\n%s", fragment)
			}
		})
	}
}
