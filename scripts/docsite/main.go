// Command docsite makes the docs site: every page of docs/ as plain HTML with
// one stylesheet and no script, so it can be read from a folder, a web server
// or GitHub Pages alike. It fails on a link that leads nowhere or is not http,
// https, mailto, a file or a heading, and on a page that the contents,
// docs/README.md, leave out.
//
//	go run ./scripts/docsite -out site      # make the site
//	go run ./scripts/docsite -reference     # make docs/reference again
package main

import (
	"bytes"
	_ "embed"
	"errors"
	"flag"
	"fmt"
	"html"
	"html/template"
	"io/fs"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
)

// repository is where a file that is not in the docs is read.
const repository = "https://github.com/marcelomatao/dispatchyard/blob/main/"

//go:embed page.html
var pageHTML string

//go:embed style.css
var style []byte

func main() {
	out := flag.String("out", "", "`folder` to make the site in, which must not exist or be empty")
	reference := flag.Bool("reference", false, "make docs/reference again from the code")
	flag.Parse()
	if err := run(".", *out, *reference); err != nil {
		fmt.Fprintln(os.Stderr, "docsite:", err)
		os.Exit(1)
	}
}

func run(root, out string, reference bool) error {
	if reference {
		pages, err := references(root)
		if err != nil {
			return err
		}
		for name, text := range pages {
			if err := write(filepath.Join(root, "docs/reference", name), []byte(text)); err != nil {
				return err
			}
		}
	}
	if out == "" {
		return nil
	}
	if in, err := os.ReadDir(out); err == nil && len(in) > 0 {
		return fmt.Errorf("%s is not empty", out)
	}
	files, err := build(root)
	if err != nil {
		return err
	}
	for name, b := range files {
		if err := write(filepath.Join(out, filepath.FromSlash(name)), b); err != nil {
			return err
		}
	}
	return nil
}

func write(name string, b []byte) error {
	if err := os.MkdirAll(filepath.Dir(name), 0o755); err != nil { //nolint:gosec // a site is for everyone
		return err
	}
	return os.WriteFile(name, b, 0o644) //nolint:gosec // as above
}

// extra are the pages from outside docs/, as they stand in the repository.
var extra = []string{"deploy/helm/README.md", "SECURITY.md"}

// build returns the site's files, by their path in it.
func build(root string) (map[string][]byte, error) {
	pages, files := map[string]doc{}, map[string][]byte{"style.css": style}
	read := func(name string) error {
		b, err := os.ReadFile(filepath.Join(root, filepath.FromSlash(name))) //nolint:gosec // a file of the repository
		if err != nil {
			return err
		}
		if !strings.HasSuffix(name, ".md") {
			files[strings.TrimPrefix(name, "docs/")] = b
			return nil
		}
		pages[name] = render(string(b), func(to string) string { return address(root, name, to) })
		return nil
	}
	err := filepath.WalkDir(filepath.Join(root, "docs"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(p, ".drawio") {
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		return read(filepath.ToSlash(rel))
	})
	if err != nil {
		return nil, err
	}
	for _, name := range extra {
		if err := read(name); err != nil {
			return nil, err
		}
	}
	if err := check(root, pages); err != nil {
		return nil, err
	}
	t := template.Must(template.New("page").Parse(pageHTML))
	for name, d := range pages {
		var b bytes.Buffer
		at := sitePath(name)
		up := strings.Repeat("../", strings.Count(at, "/"))
		err := t.Execute(&b, map[string]any{
			"Title": d.title, "Up": up, "Home": name == contents,
			"Body":     template.HTML(d.html),                         //nolint:gosec // render escapes all text
			"Contents": template.HTML(nav(pages[contents], name, up)), //nolint:gosec // as above
			"Edit":     repository + name,
		})
		if err != nil {
			return nil, err
		}
		files[at] = b.Bytes()
	}
	return files, nil
}

// contents is the page whose list of links is on the side of every page.
const contents = "docs/README.md"

// sitePath is where the page of the repository's file name is in the site.
func sitePath(name string) string {
	switch name {
	case contents:
		return "index.html"
	case "deploy/helm/README.md":
		return "helm-chart.html"
	}
	return strings.TrimSuffix(strings.TrimPrefix(name, "docs/"), ".md") + ".html"
}

// inSite reports whether the site has the repository's file name.
func inSite(name string) bool {
	return strings.HasPrefix(name, "docs/") || slices.Contains(extra, name)
}

// outside reports whether a link leads out of the repository, to an http or
// https address or a mailbox. One with any other scheme, or a host with none,
// is an error.
func outside(to string) (bool, error) {
	u, err := url.Parse(to)
	switch {
	case err != nil:
	case u.Scheme == "" && u.Host == "":
		return false, nil
	case u.Scheme == "mailto", (u.Scheme == "http" || u.Scheme == "https") && u.Host != "":
		return true, nil
	}
	return true, errors.New("not an http, https or mailto address, a file or a heading")
}

// target is the repository's file that a link on page leads to, and the
// heading there; file is empty for an address outside it.
func target(page, to string) (file, anchor string) {
	if out, _ := outside(to); out { // check says what is wrong with it
		return "", ""
	}
	file, anchor, _ = strings.Cut(to, "#")
	if file == "" {
		return page, anchor
	}
	return path.Join(path.Dir(page), file), anchor
}

// address is where a link on page leads in the site.
func address(root, page, to string) string {
	file, anchor := target(page, to)
	switch {
	case file == "":
		return to
	case !inSite(file):
		if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(file))); err == nil && info.IsDir() { //nolint:gosec // a link in the repository's own docs
			file = strings.Replace(repository, "/blob/", "/tree/", 1) + file
			return file
		}
		to = repository + file
	default:
		if strings.HasSuffix(file, ".md") {
			file = sitePath(file)
		}
		to = strings.Repeat("../", strings.Count(sitePath(page), "/")) + strings.TrimPrefix(file, "docs/")
	}
	if anchor != "" {
		to += "#" + anchor
	}
	return to
}

// check finds every link that leads nowhere, and every page that no contents
// list.
func check(root string, pages map[string]doc) error {
	var wrong []error
	listed := map[string]bool{contents: true}
	for name, d := range pages {
		for _, to := range d.links {
			if _, err := outside(to); err != nil {
				wrong = append(wrong, fmt.Errorf("%s links to %s, which is %w", name, to, err))
				continue
			}
			file, anchor := target(name, to)
			if file == "" {
				continue
			}
			if name == contents {
				listed[file] = true
			}
			if _, err := os.Stat(filepath.Join(root, filepath.FromSlash(file))); err != nil || strings.HasPrefix(file, "..") {
				wrong = append(wrong, fmt.Errorf("%s links to %s, which is not there", name, to))
			} else if p, ok := pages[file]; ok && anchor != "" && !p.ids[anchor] {
				wrong = append(wrong, fmt.Errorf("%s links to %s, and %s has no such heading", name, to, file))
			}
		}
	}
	for name := range pages {
		if !listed[name] {
			wrong = append(wrong, fmt.Errorf("%s is not in the contents, %s", name, contents))
		}
	}
	slices.SortFunc(wrong, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })
	return errors.Join(wrong...)
}

// nav is the contents as the side of page has them: each heading of the
// contents, and the pages it lists.
func nav(d doc, page, up string) string {
	var b strings.Builder
	lines, open := strings.Split(d.html, "\n"), false
	for _, line := range lines {
		if text, ok := strings.CutPrefix(line, "<h2 "); ok {
			if open {
				b.WriteString("</ul>\n")
			}
			_, text, _ = strings.Cut(text, ">")
			b.WriteString("<h2>" + strings.TrimSuffix(text, "</h2>") + "</h2>\n<ul>\n")
			open = true
			continue
		}
		item, ok := strings.CutPrefix(line, `<li><a href="`)
		if !ok || !open {
			continue
		}
		to, rest, _ := strings.Cut(item, `"`)
		text, _, _ := strings.Cut(strings.TrimPrefix(rest, ">"), "</a>")
		here := ""
		if html.UnescapeString(to) == sitePath(page) {
			here = ` aria-current="page"`
		}
		if out, _ := outside(html.UnescapeString(to)); !out {
			to = up + to
		}
		fmt.Fprintf(&b, "<li><a href=\"%s\"%s>%s</a></li>\n", to, here, text)
	}
	if open {
		b.WriteString("</ul>\n")
	}
	return b.String()
}
