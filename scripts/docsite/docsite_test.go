package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const root = "../.."

// The reference pages say what the program does now.
func TestTheReferenceIsMadeFromTheCode(t *testing.T) {
	pages, err := references(root)
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range pages {
		got, err := os.ReadFile(filepath.Join(root, "docs/reference", name))
		if err != nil || string(got) != want {
			t.Errorf("docs/reference/%s is not what the code says (%v): run go run ./scripts/docsite -reference", name, err)
		}
	}
	there, err := os.ReadDir(filepath.Join(root, "docs/reference"))
	if err != nil || len(there) != len(pages) {
		t.Errorf("docs/reference has %d pages, want %d: %v", len(there), len(pages), err)
	}
}

// A command that the page of commands leaves out fails it.
func TestTheReferenceLacksNoCommand(t *testing.T) {
	all := asked
	t.Cleanup(func() { asked = all })
	asked = slices.DeleteFunc(slices.Clone(all), func(c string) bool { return c == "rules reject" })
	if _, err := commandsPage(""); err == nil || !strings.Contains(err.Error(), "rules reject") {
		t.Errorf("commandsPage without a command = %v", err)
	}
}

// The site builds: no link leads nowhere, and the contents have every page.
func TestTheSiteBuilds(t *testing.T) {
	files, err := build(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"index.html", "local.html", "cluster.html", "reference/settings.html", "security/README.html", "helm-chart.html", "SECURITY.html", "images/overview.png", "style.css"} {
		if len(files[name]) == 0 {
			t.Errorf("the site has no %s", name)
		}
	}
	for name, b := range files {
		if strings.HasSuffix(name, ".html") && (strings.Contains(string(b), "<script") || !strings.Contains(string(b), "<title>")) {
			t.Errorf("%s has a script, or no title", name)
		}
	}
	page := string(files["security/README.html"])
	for _, want := range []string{
		`<link rel="stylesheet" href="../style.css">`, `<a href="../cluster.html#roles">`, `<a href="../SECURITY.html">`,
		`<li><a href="../security/README.html" aria-current="page">The security model</a></li>`, `href="` + repository + `internal/blocker/answer/SPEC.md"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("security/README.html lacks %s", want)
		}
	}
}

// Every setting has a word about it, under its name in the file.
func TestEverySettingIsExplained(t *testing.T) {
	page, err := settingsPage(root)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"## `mode`\n\n`mode` is", "## `tls_cert_file`, `tls_key_file`\n", "## `agent_protocols`", "`agents_file`"} {
		if !strings.Contains(page, want) {
			t.Errorf("the page lacks %q", want)
		}
	}
	if strings.Contains(page, "LoadRoles") || strings.Contains(page, "OIDCIssuer") {
		t.Error("the page names the code's own functions or fields")
	}
}

func TestRender(t *testing.T) {
	for _, c := range []struct{ name, src, want string }{
		{"a paragraph goes on", "One\nline `a < b`,\n**bold _x_** and *it*.", "<p>One\nline <code>a &lt; b</code>,\n<strong>bold _x_</strong> and <em>it</em>.</p>\n"},
		{"code over two lines", "Run `a\nb`.", "<p>Run <code>a\nb</code>.</p>\n"},
		{"HTML is text", "<script>alert(1)</script> & <b>", "<p>&lt;script&gt;alert(1)&lt;/script&gt; &amp; &lt;b&gt;</p>\n"},
		{"links", "[a](b.md) ![i](c.png) <https://d.example>", `<p><a href="b.md">a</a> <img src="c.png" alt="i"> <a href="https://d.example">https://d.example</a></p>` + "\n"},
		{"a link holds no HTML", `[a](b"onclick="x)`, `<p><a href="b&#34;onclick=&#34;x">a</a></p>` + "\n"},
		{"brackets that link nowhere", "a [b] (c) [d", "<p>a [b] (c) [d</p>\n"},
		{"escapes", `\*a\* 2 * 3 * 4`, "<p>*a* 2 * 3 * 4</p>\n"},
		{"fence", "```sh\na <b>\n\n  c\n```\nafter", "<pre><code>a &lt;b&gt;\n\n  c\n</code></pre>\n<p>after</p>\n"},
		{"quote", "> a\n> b", "<blockquote>\n<p>a\nb</p>\n</blockquote>\n"},
		{"list", "- a\n  more\n- b\n  - c\n\nend", "<ul>\n<li>a\nmore</li>\n<li>b\n<ul>\n<li>c</li>\n</ul>\n</li>\n</ul>\n<p>end</p>\n"},
		{"steps with code", "1. a\n\n   ```\n   x\n   ```\n2. b", "<ol>\n<li>a\n<pre><code>x\n</code></pre>\n</li>\n<li>b</li>\n</ol>\n"},
		{"table", "| a | b |\n|---|---|\n| `x|y` | c \\| d |", "<div class=\"wide\"><table>\n<thead><tr><th>a</th><th>b</th></tr>\n</thead>\n<tbody>\n" +
			"<tr><td><code>x|y</code></td><td>c | d</td></tr>\n</tbody></table></div>\n"},
	} {
		if got := render(c.src, nil).html; got != c.want {
			t.Errorf("%s:\n%q\n is\n%q\nwant\n%q", c.name, c.src, got, c.want)
		}
	}
	d := render("# The `x` page\n## A, b & C-d\n## A, b & C-d\n[x](#a-b--c-d)", nil)
	if d.title != "The x page" || !d.ids["the-x-page"] || !d.ids["a-b--c-d"] || !d.ids["a-b--c-d-1"] || len(d.links) != 1 {
		t.Errorf("title %q, anchors %v, links %v", d.title, d.ids, d.links)
	}
}

// A link is http, https or mailto, a file or a heading; any other stops the
// build.
func TestOnlySomeKindsOfLinkAreTaken(t *testing.T) {
	for to, want := range map[string]struct{ out, bad bool }{
		"https://example.com/a?b=c#d": {out: true}, "http://127.0.0.1:8080": {out: true}, "HTTPS://example.com": {out: true}, "mailto:a@example.com": {out: true},
		"b.md": {}, "../a/b.md#c": {}, "#c": {},
		"javascript://example.com/%0ax": {bad: true}, "JavaScript:x": {bad: true}, "data:text/html,x": {bad: true}, "file:///etc": {bad: true}, "ftp://example.com": {bad: true},
		"//example.com/a": {bad: true}, "https:a": {bad: true}, "java\tscript:x": {bad: true},
	} {
		if out, err := outside(to); (err != nil) != want.bad || out != (want.out || want.bad) {
			t.Errorf("outside(%q) = %v, %v; want %+v", to, out, err, want)
		}
	}
}

// A link that leads nowhere, or to a heading that is not there, stops the
// build, and so does a page that nobody would find.
func TestCheckFindsWhatIsWrong(t *testing.T) {
	dir := t.TempDir()
	put := func(name, text string) {
		if err := write(filepath.Join(dir, name), []byte(text)); err != nil {
			t.Fatal(err)
		}
	}
	put("docs/README.md", "# Contents\n## All\n- [A](a.md)\n- [Chart](../deploy/helm/README.md)\n- [Security](../SECURITY.md)\n")
	put("docs/a.md", "# A\n[gone](b.md) [no heading](#nope) [out](../../x.md) [good](#a) [web](https://example.com) [odd](javascript://example.com/x)")
	put("docs/lost.md", "# Lost")
	put("deploy/helm/README.md", "# Chart")
	put("SECURITY.md", "# Security")
	_, err := build(dir)
	if err == nil {
		t.Fatal("the site was built")
	}
	for _, want := range []string{"links to b.md, which is not there", "links to #nope", "links to ../../x.md", "docs/a.md links to javascript://example.com/x, which is not an http",
		"docs/lost.md is not in the contents"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("%v: lacks %q", err, want)
		}
	}
	if n := strings.Count(err.Error(), "\n") + 1; n != 5 {
		t.Errorf("%d problems, want 5: %v", n, err)
	}
}
