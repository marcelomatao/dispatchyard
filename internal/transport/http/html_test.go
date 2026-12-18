package httptransport

import (
	"strings"
	"testing"

	"golang.org/x/net/html"
)

// page is a parsed HTML page, for tests to look into the way a browser
// would read it.
type page struct {
	root *html.Node
}

// parsePage parses body as a browser does, or fails the test.
func parsePage(t *testing.T, body string) page {
	t.Helper()
	root, err := html.Parse(strings.NewReader(body))
	if err != nil {
		t.Fatalf("the page does not parse: %v\n%s", err, body)
	}
	return page{root: root}
}

// all returns the elements called tag, every one when tag is "", in
// document order.
func (p page) all(tag string) []*html.Node {
	return elements(p.root, tag)
}

// byID returns the element whose id is id, or nil.
func (p page) byID(id string) *html.Node {
	for _, n := range p.all("") {
		if attr(n, "id") == id {
			return n
		}
	}
	return nil
}

// text returns the page's text, as a person reads it.
func (p page) text() string { return textOf(p.root) }

func elements(n *html.Node, tag string) []*html.Node {
	var out []*html.Node
	for d := range n.Descendants() {
		if d.Type == html.ElementNode && (tag == "" || d.Data == tag) {
			out = append(out, d)
		}
	}
	return out
}

// attr returns n's attribute key, or "".
func attr(n *html.Node, key string) string {
	for _, a := range n.Attr {
		if a.Key == key {
			return a.Val
		}
	}
	return ""
}

// textOf returns the text inside n, with runs of white space made one
// space.
func textOf(n *html.Node) string {
	var b strings.Builder
	for d := range n.Descendants() {
		if d.Type == html.TextNode {
			b.WriteString(d.Data)
			b.WriteByte(' ')
		}
	}
	return strings.Join(strings.Fields(b.String()), " ")
}

// checkNoInlineCode fails the test when the page carries code or style a
// strict policy would block, or that the board never needs: a script that
// is not one of the broker's own files, an event-handler attribute, a
// style attribute or element, a javascript: URL, or a base element.
func checkNoInlineCode(t *testing.T, p page) {
	t.Helper()
	for _, n := range p.all("") {
		for _, a := range n.Attr {
			if strings.HasPrefix(strings.ToLower(a.Key), "on") || a.Key == "style" {
				t.Errorf("<%s> has the attribute %s=%q", n.Data, a.Key, a.Val)
			}
			if v := strings.ToLower(strings.TrimSpace(a.Val)); strings.HasPrefix(v, "javascript:") {
				t.Errorf("<%s %s> is a javascript: URL", n.Data, a.Key)
			}
		}
		switch n.Data {
		case "script":
			if !strings.HasPrefix(attr(n, "src"), "/static/") || n.FirstChild != nil {
				t.Errorf("a script that is not one of the broker's files: src=%q", attr(n, "src"))
			}
		case "style", "base", "iframe", "object", "embed":
			t.Errorf("the page has a <%s> element", n.Data)
		}
	}
}
