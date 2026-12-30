package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"

	mcpv4 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v4"
	"github.com/marcelomatao/dispatchyard/internal/cli"
)

// made starts each page that is made from the code.
const made = "\n*Made from the code by `go run ./scripts/docsite -reference`. Do not edit it here.*\n"

// references are the pages under docs/reference, each made from what the
// program itself reads, so that none says what the program does not do.
func references(root string) (map[string]string, error) {
	out := map[string]string{}
	for name, page := range map[string]func(string) (string, error){
		"settings.md": settingsPage, "agent-tools.md": toolsPage, "admin-api.md": adminPage, "commands.md": commandsPage,
	} {
		text, err := page(root)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		out[name] = strings.TrimRight(text, "\n") + "\n"
	}
	return out, nil
}

// seeFunc is a pointer to a function, which only a reader of the code has.
var seeFunc = regexp.MustCompile(`\s*\(see \w+\)`)

// settingsPage lists the settings with what config.Settings says of each.
func settingsPage(root string) (string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), filepath.Join(root, "internal/config/config.go"), nil, parser.ParseComments)
	if err != nil {
		return "", err
	}
	var fields []*ast.Field
	ast.Inspect(file, func(n ast.Node) bool {
		if t, ok := n.(*ast.TypeSpec); ok && t.Name.Name == "Settings" {
			if s, ok := t.Type.(*ast.StructType); ok {
				fields = s.Fields.List
			}
		}
		return true
	})
	if len(fields) == 0 {
		return "", fmt.Errorf("no Settings in internal/config")
	}
	names := map[string]string{} // by the field's own
	name := func(f *ast.Field) string {
		tag, _ := strconv.Unquote(f.Tag.Value)
		return reflect.StructTag(tag).Get("json")
	}
	for _, f := range fields {
		names[f.Names[0].Name] = name(f)
	}
	longest := slices.SortedFunc(maps.Keys(names), func(a, b string) int { return cmp.Compare(len(b), len(a)) })
	inCode := regexp.MustCompile(`\b(` + strings.Join(longest, "|") + `)\b`)
	var b strings.Builder
	b.WriteString("# Settings\n" + made + `
A broker reads its settings from the JSON file that ` + "`dispatchyard server --config FILE`" + ` names. Each can
also come from the environment, where it wins over the file: ` + "`DISPATCHYARD_`" + ` and the setting's name in
capitals, such as ` + "`DISPATCHYARD_LISTEN`" + `. In local mode ` + "`dispatchyard up`" + ` keeps the file for you. The
[Helm chart](../../deploy/helm/README.md) writes it from its values.

At the start the broker checks them all, says everything that is wrong at once, and does not run with a
setting that would weaken security.
`)
	for i := 0; i < len(fields); i++ {
		group := []string{"`" + name(fields[i]) + "`"}
		said := fields[i].Doc.Text()
		for i+1 < len(fields) && fields[i+1].Doc == nil {
			i++
			group = append(group, "`"+name(fields[i])+"`")
		}
		said = inCode.ReplaceAllStringFunc(seeFunc.ReplaceAllString(said, ""), func(f string) string { return "`" + names[f] + "`" })
		fmt.Fprintf(&b, "\n## %s\n\n%s", strings.Join(group, ", "), quoteURLs(said))
	}
	return b.String(), nil
}

// quoteURLs keeps what looks like a template from being read as a mark.
func quoteURLs(s string) string { return strings.ReplaceAll(s, "*", "\\*") }

// schema is what the pages use of JSON Schema.
type schema struct {
	Type        any                `json:"type"`
	Description string             `json:"description"`
	Properties  map[string]*schema `json:"properties"`
	Required    []string           `json:"required"`
	Enum        []any              `json:"enum"`
	Items       *schema            `json:"items"`
	Ref         string             `json:"$ref"`
	Format      string             `json:"format"`
}

func (s *schema) kind() string {
	switch {
	case s == nil:
		return ""
	case len(s.Enum) > 0:
		var of []string
		for _, e := range s.Enum {
			of = append(of, fmt.Sprintf("`%v`", e))
		}
		return "one of " + strings.Join(of, ", ")
	case s.Items != nil:
		return "list of " + cmp.Or(s.Items.kind(), "values")
	case s.Ref != "":
		return "[" + shortRef(s.Ref) + "](#" + slug(shortRef(s.Ref)) + ")"
	}
	t, _ := s.Type.(string)
	return cmp.Or(t, "value")
}

func shortRef(ref string) string {
	return strings.TrimPrefix(strings.TrimPrefix(ref[strings.LastIndex(ref, "/")+1:], "v1"), "AdminService")
}

// rows writes a table of s's fields, with those of an object within it named
// after it.
func (s *schema) rows(b *strings.Builder, under string) {
	for _, name := range slices.Sorted(maps.Keys(s.Properties)) {
		p := s.Properties[name]
		need := ""
		if slices.Contains(s.Required, name) {
			need = "yes"
		}
		fmt.Fprintf(b, "| `%s%s` | %s | %s | %s |\n", under, name, p.kind(), need, cell(p.Description))
		if p.Properties != nil {
			p.rows(b, under+name+".")
		}
		if p.Items != nil && p.Items.Properties != nil {
			p.Items.rows(b, under+name+"[].")
		}
	}
}

func (s *schema) table(b *strings.Builder) {
	if len(s.Properties) == 0 {
		b.WriteString("Nothing.\n")
		return
	}
	b.WriteString("| Field | Type | Required | What it is |\n|---|---|---|---|\n")
	s.rows(b, "")
}

func cell(s string) string {
	return strings.ReplaceAll(strings.ReplaceAll(strings.Join(strings.Fields(s), " "), "|", "\\|"), "*", "\\*")
}

// toolsPage lists the MCP tools with their newest schemas, as a broker does.
func toolsPage(string) (string, error) {
	tools, err := mcpv4.Tools()
	if err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("# The agents' tools\n" + made + `
An agent reaches the broker over MCP, the Model Context Protocol: on its own computer by running
` + "`dispatchyard mcp`" + `, and on a cluster at the broker's https address with a [token](../agent-tokens.md). It
finds these tools there, with the same schemas.
`)
	for _, t := range tools {
		fmt.Fprintf(&b, "\n## %s\n\n%s\n", t.Name, t.Description)
		for _, part := range []struct {
			title string
			raw   []byte
		}{{"What it takes", t.Input}, {"What it gives back", t.Output}} {
			var s schema
			if err := json.Unmarshal(part.raw, &s); err != nil {
				return "", err
			}
			fmt.Fprintf(&b, "\n**%s**\n\n", part.title)
			s.table(&b)
		}
	}
	return b.String(), nil
}

// adminPage lists the admin API from its OpenAPI file.
func adminPage(root string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(root, "api/dispatchyard/admin/v1/admin.swagger.json")) //nolint:gosec // a file of the repository
	if err != nil {
		return "", err
	}
	var api struct {
		Paths map[string]map[string]struct {
			Summary    string `json:"summary"`
			Parameters []struct {
				schema
				Name     string  `json:"name"`
				In       string  `json:"in"`
				Required bool    `json:"required"`
				Schema   *schema `json:"schema"`
			} `json:"parameters"`
			Responses map[string]struct {
				Schema *schema `json:"schema"`
			} `json:"responses"`
		} `json:"paths"`
		Definitions map[string]*schema `json:"definitions"`
	}
	if err := json.Unmarshal(raw, &api); err != nil {
		return "", err
	}
	var b strings.Builder
	b.WriteString("# The admin API\n" + made + `
The board's and the command line's own view of the broker, for tools of yours. It is gRPC, defined in
[admin.proto](../../api/dispatchyard/admin/v1/admin.proto), and the same as JSON under ` + "`/v1/`" + ` on the
broker's https address. The [OpenAPI file](../../api/dispatchyard/admin/v1/admin.swagger.json) is
what this page is made from.

- **Cluster mode:** send the ID token of a person's sign-in as ` + "`Authorization: Bearer TOKEN`" + `. What the
  person may do is what the [roles file](../cluster.md#roles) gives their groups. Health needs no sign-in.
- **Local mode:** the whole API is on the broker's socket, for the user who runs it. The loopback port answers
  health alone.

An error is a JSON object with ` + "`code`" + `, a gRPC status code, and ` + "`message`" + `.
`)
	for _, path := range slices.Sorted(maps.Keys(api.Paths)) {
		for _, method := range slices.Sorted(maps.Keys(api.Paths[path])) {
			op := api.Paths[path][method]
			fmt.Fprintf(&b, "\n## %s %s\n\n%s\n", strings.ToUpper(method), path, quoteURLs(op.Summary))
			if len(op.Parameters) > 0 {
				b.WriteString("\n| Parameter | Where | Type | Required | What it is |\n|---|---|---|---|---|\n")
			}
			for _, p := range op.Parameters {
				need, kind := "", p.kind()
				if p.Required {
					need = "yes"
				}
				if p.Schema != nil {
					kind = p.Schema.kind()
				}
				fmt.Fprintf(&b, "| `%s` | %s | %s | %s | %s |\n", p.Name, p.In, kind, need, cell(p.Description))
			}
			if ok := op.Responses["200"].Schema; ok != nil {
				fmt.Fprintf(&b, "\nGives back %s.\n", ok.kind())
			}
		}
	}
	b.WriteString("\n## The objects\n")
	for _, name := range slices.Sorted(maps.Keys(api.Definitions)) {
		d := api.Definitions[name]
		fmt.Fprintf(&b, "\n### %s\n\n", shortRef("/"+name))
		if d.Description != "" {
			b.WriteString(quoteURLs(d.Description) + "\n\n")
		}
		if len(d.Enum) > 0 {
			b.WriteString("It is " + d.kind() + ".\n")
			continue
		}
		d.table(&b)
	}
	return b.String(), nil
}

// asked are the commands whose help the page has, in its order.
var asked = []string{
	"up", "server", "mcp", "migrate", "node", "node join", "exec", "login",
	"ctl", "blockers list", "blockers show", "blockers answer", "blockers overrule", "agents list", "customers list", "customers create",
	"rules list", "rules show", "rules propose", "rules confirm", "rules reject", "rules rollback", "rules remove", "learned list", "learned rollback",
	"log verify", "log export", "log import", "log replay", "log remove",
	"plugins keygen", "plugins sign", "plugins verify", "plugins serve", "keys checkpoint", "keys machine-ca", "keys install",
}

// commandsPage has each command's own help.
func commandsPage(string) (string, error) {
	var b strings.Builder
	b.WriteString("# The command line\n" + made + "\nEverything is one program, `dispatchyard`. Each command prints this help with `--help`.\n")
	help := func(args ...string) string {
		var out bytes.Buffer
		cli.Run(context.Background(), append(args, "--help"), "VERSION", &out, &out)
		return strings.ReplaceAll(strings.TrimSpace(out.String()), "\t", "    ")
	}
	fmt.Fprintf(&b, "\n```\n%s\n```\n", help())
	for _, c := range asked {
		text := help(strings.Fields(c)...)
		if !strings.HasPrefix(text, "usage: dispatchyard "+strings.Fields(c)[0]) {
			return "", fmt.Errorf("dispatchyard %s has no help: %q", c, text)
		}
		fmt.Fprintf(&b, "\n## dispatchyard %s\n\n```\n%s\n```\n", c, text)
	}
	for _, group := range []string{"blockers", "agents", "customers", "rules", "learned"} {
		_, commands, _ := strings.Cut(help(group), "Commands:\n")
		for line := range strings.Lines(commands) {
			if f := strings.Fields(line); strings.HasPrefix(line, "  ") && !slices.Contains(asked, group+" "+f[0]) {
				return "", fmt.Errorf("the page lacks dispatchyard %s %s", group, f[0])
			}
		}
	}
	return b.String(), nil
}
