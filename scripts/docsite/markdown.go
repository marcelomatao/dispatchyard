package main

import (
	"fmt"
	"html"
	"regexp"
	"strings"
	"unicode"
)

// doc is one page read from Markdown.
type doc struct {
	title string
	html  string
	ids   map[string]bool // its headings' anchors
	links []string        // every address it links to, as written
	heads []heading
}

type heading struct {
	level    int
	text, id string
}

// renderer turns the Markdown that the docs are written in into HTML: headings,
// paragraphs, nested lists, tables, quotes, fenced code, images, links, bold,
// italics and code. It is no whole Markdown: what it does not know stays text,
// and all text is escaped, so a page can hold no HTML of its own.
type renderer struct {
	doc
	// address says where a link that a page has as written leads.
	address func(string) string
	out     strings.Builder
}

// render reads src. address maps each link; nil keeps them as they are.
func render(src string, address func(string) string) doc {
	if address == nil {
		address = func(s string) string { return s }
	}
	r := &renderer{doc: doc{ids: map[string]bool{}}, address: address}
	r.blocks(strings.Split(strings.ReplaceAll(src, "\r\n", "\n"), "\n"))
	r.html = r.out.String()
	return r.doc
}

var (
	headingLine = regexp.MustCompile(`^(#{1,6})\s+(.*?)\s*#*$`)
	itemLine    = regexp.MustCompile(`^(\s*)([-*]|\d+\.)\s+(.*)$`)
	fenceLine   = regexp.MustCompile("^(\\s*)(```+)\\s*([A-Za-z0-9_+-]*)\\s*$")
	ruleLine    = regexp.MustCompile(`^\s*\|?[\s:|-]*-[\s:|-]*$`)
)

// blocks renders lines, one block after another.
func (r *renderer) blocks(lines []string) {
	for i := 0; i < len(lines); {
		line := lines[i]
		switch {
		case strings.TrimSpace(line) == "":
			i++
		case fenceLine.MatchString(line):
			i = r.fence(lines, i)
		case headingLine.MatchString(line):
			m := headingLine.FindStringSubmatch(line)
			r.heading(len(m[1]), m[2])
			i++
		case strings.HasPrefix(line, ">"):
			var in []string
			for ; i < len(lines) && strings.HasPrefix(lines[i], ">"); i++ {
				in = append(in, strings.TrimPrefix(strings.TrimPrefix(lines[i], ">"), " "))
			}
			r.out.WriteString("<blockquote>\n")
			r.blocks(in)
			r.out.WriteString("</blockquote>\n")
		case itemLine.MatchString(line):
			i = r.list(lines, i)
		case strings.Contains(line, "|") && i+1 < len(lines) && strings.Contains(lines[i+1], "|") && ruleLine.MatchString(lines[i+1]):
			i = r.table(lines, i)
		default:
			var in []string
			for ; i < len(lines) && !r.starts(lines[i]); i++ {
				in = append(in, strings.TrimSpace(lines[i]))
			}
			r.out.WriteString("<p>" + r.inline(strings.Join(in, "\n")) + "</p>\n")
		}
	}
}

// starts reports whether line ends a paragraph before it.
func (r *renderer) starts(line string) bool {
	return strings.TrimSpace(line) == "" || fenceLine.MatchString(line) || headingLine.MatchString(line) ||
		strings.HasPrefix(line, ">") || itemLine.MatchString(line)
}

func (r *renderer) heading(level int, text string) {
	id := slug(text)
	for n, base := 1, id; r.ids[id]; n++ {
		id = fmt.Sprintf("%s-%d", base, n)
	}
	r.ids[id] = true
	r.heads = append(r.heads, heading{level: level, text: plain(text), id: id})
	if level == 1 && r.title == "" {
		r.title = plain(text)
	}
	fmt.Fprintf(&r.out, "<h%d id=\"%s\">%s</h%d>\n", level, id, r.inline(text), level)
}

// slug is the anchor that GitHub gives a heading, so that a link works there
// and here.
func slug(text string) string {
	var b strings.Builder
	for _, c := range strings.ToLower(plain(text)) {
		switch {
		case c == ' ' || c == '-':
			b.WriteByte('-')
		case c == '_' || unicode.IsLetter(c) || unicode.IsDigit(c):
			b.WriteRune(c)
		}
	}
	return b.String()
}

var markup = regexp.MustCompile(`!?\[([^\]]*)\]\([^)]*\)`)

// plain is text without its marks.
func plain(text string) string {
	return strings.NewReplacer("`", "", "**", "").Replace(markup.ReplaceAllString(text, "$1"))
}

func (r *renderer) fence(lines []string, i int) int {
	m := fenceLine.FindStringSubmatch(lines[i])
	indent, mark := len(m[1]), m[2]
	var code []string
	for i++; i < len(lines) && strings.TrimSpace(lines[i]) != mark; i++ {
		l := lines[i]
		for n := 0; n < indent && strings.HasPrefix(l, " "); n++ {
			l = l[1:]
		}
		code = append(code, l)
	}
	fmt.Fprintf(&r.out, "<pre><code>%s\n</code></pre>\n", html.EscapeString(strings.Join(code, "\n")))
	return i + 1
}

// list renders the list that starts at lines[i]. An item goes on with what is
// indented under it, and with lines that start nothing else.
func (r *renderer) list(lines []string, i int) int {
	first := itemLine.FindStringSubmatch(lines[i])
	indent, ordered := len(first[1]), first[2] != "-" && first[2] != "*"
	tag := "ul"
	if ordered {
		tag = "ol"
	}
	fmt.Fprintf(&r.out, "<%s>\n", tag)
	for i < len(lines) {
		m := itemLine.FindStringSubmatch(lines[i])
		if m == nil || len(m[1]) != indent || (m[2] != "-" && m[2] != "*") != ordered {
			break
		}
		item, inner := []string{m[3]}, len(lines[i])-len(m[3])
		for i++; i < len(lines); i++ {
			l := lines[i]
			switch lead := len(l) - len(strings.TrimLeft(l, " ")); {
			case strings.TrimSpace(l) == "":
				if i+1 < len(lines) && len(lines[i+1])-len(strings.TrimLeft(lines[i+1], " ")) >= inner && strings.TrimSpace(lines[i+1]) != "" {
					item = append(item, "")
					continue
				}
			case lead > indent:
				item = append(item, l[min(lead, inner):])
				continue
			case !r.starts(l) && item[len(item)-1] != "":
				item = append(item, l)
				continue
			}
			break
		}
		r.out.WriteString("<li>")
		r.item(item)
		r.out.WriteString("</li>\n")
		for i < len(lines) && strings.TrimSpace(lines[i]) == "" && i+1 < len(lines) && itemLine.MatchString(lines[i+1]) &&
			len(itemLine.FindStringSubmatch(lines[i+1])[1]) == indent {
			i++
		}
	}
	fmt.Fprintf(&r.out, "</%s>\n", tag)
	return i
}

// item renders one item: its first paragraph bare, then any blocks under it.
func (r *renderer) item(lines []string) {
	n := 1
	for n < len(lines) && !r.starts(lines[n]) {
		n++
	}
	r.out.WriteString(r.inline(strings.Join(lines[:n], "\n")))
	if n < len(lines) {
		r.out.WriteString("\n")
		r.blocks(lines[n:])
	}
}

func (r *renderer) table(lines []string, i int) int {
	row := func(line, tag string) {
		r.out.WriteString("<tr>")
		for _, c := range cells(line) {
			fmt.Fprintf(&r.out, "<%s>%s</%s>", tag, r.inline(c), tag)
		}
		r.out.WriteString("</tr>\n")
	}
	r.out.WriteString("<div class=\"wide\"><table>\n<thead>")
	row(lines[i], "th")
	r.out.WriteString("</thead>\n<tbody>\n")
	for i += 2; i < len(lines) && strings.Contains(lines[i], "|"); i++ {
		row(lines[i], "td")
	}
	r.out.WriteString("</tbody></table></div>\n")
	return i
}

// cells are a table row's, split at each | that is not escaped or in code.
func cells(line string) []string {
	line = strings.TrimSuffix(strings.TrimPrefix(strings.TrimSpace(line), "|"), "|")
	var out []string
	var cell strings.Builder
	code := false
	for i := 0; i < len(line); i++ {
		switch c := line[i]; {
		case c == '\\' && i+1 < len(line) && line[i+1] == '|':
			cell.WriteByte('|')
			i++
		case c == '|' && !code:
			out = append(out, strings.TrimSpace(cell.String()))
			cell.Reset()
		default:
			if c == '`' {
				code = !code
			}
			cell.WriteByte(c)
		}
	}
	return append(out, strings.TrimSpace(cell.String()))
}

var (
	codeSpan = regexp.MustCompile("(?s)^(`+)(.+?)`+")
	image    = regexp.MustCompile(`^!\[([^\]]*)\]\(([^)\s]+)\)`)
	auto     = regexp.MustCompile(`^<(https?://[^>\s]+)>`)
	bold     = regexp.MustCompile(`(?s)^\*\*(.+?)\*\*`)
	italic   = regexp.MustCompile(`(?s)^\*([^*\s][^*]*)\*`)
)

// inline renders what is within a block.
func (r *renderer) inline(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		rest := s[i:]
		if m := codeSpan.FindStringSubmatch(rest); m != nil {
			b.WriteString("<code>" + html.EscapeString(strings.TrimSpace(m[2])) + "</code>")
			i += len(m[0])
		} else if m := image.FindStringSubmatch(rest); m != nil {
			fmt.Fprintf(&b, `<img src="%s" alt="%s">`, html.EscapeString(r.link(m[2])), html.EscapeString(m[1]))
			i += len(m[0])
		} else if text, to, n := linkAt(rest); n > 0 {
			fmt.Fprintf(&b, `<a href="%s">%s</a>`, html.EscapeString(r.link(to)), r.inline(text))
			i += n
		} else if m := auto.FindStringSubmatch(rest); m != nil {
			fmt.Fprintf(&b, `<a href="%s">%s</a>`, html.EscapeString(r.link(m[1])), html.EscapeString(m[1]))
			i += len(m[0])
		} else if m := bold.FindStringSubmatch(rest); m != nil {
			b.WriteString("<strong>" + r.inline(m[1]) + "</strong>")
			i += len(m[0])
		} else if m := italic.FindStringSubmatch(rest); m != nil {
			b.WriteString("<em>" + r.inline(m[1]) + "</em>")
			i += len(m[0])
		} else {
			if s[i] == '\\' && i+1 < len(s) && strings.IndexByte("\\`*_[]<>|#-", s[i+1]) >= 0 {
				i++
			}
			b.WriteString(html.EscapeString(s[i : i+1]))
			i++
		}
	}
	return b.String()
}

// linkAt reads [text](address) at the start of s, and says how long it is, or
// 0. The text may hold an image.
func linkAt(s string) (text, to string, n int) {
	if !strings.HasPrefix(s, "[") {
		return "", "", 0
	}
	depth := 0
	for i := range len(s) {
		switch s[i] {
		case '[':
			depth++
		case ']':
			depth--
		}
		if depth > 0 {
			continue
		}
		if !strings.HasPrefix(s[i+1:], "(") {
			return "", "", 0
		}
		end := strings.IndexAny(s[i+2:], ") \n")
		if end < 1 || s[i+2+end] != ')' {
			return "", "", 0
		}
		return s[1:i], s[i+2 : i+2+end], i + 3 + end
	}
	return "", "", 0
}

func (r *renderer) link(to string) string {
	r.links = append(r.links, to)
	return r.address(to)
}
