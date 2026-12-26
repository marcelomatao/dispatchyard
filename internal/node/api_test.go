package node

import (
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// nodeAPI is everything the node agent's package offers other code: its
// exported names, and its methods by type. A name joins it only by
// changing this list in review, and only if it neither runs nor stops
// anything on anyone's behalf.
var nodeAPI = []string{
	"Agent", "Agent.Run", "DefaultEvery", "GPUQuery", "Meter", "Meter.Measure", "NewMeter",
	"Report", "ReportHandler", "ReportPath", "Reporter",
	// The brokers' routes a node agent calls to mark a lease's step as
	// started under its cap, and to record its peak. They run nothing:
	// dispatchyard exec starts the step itself, as whoever runs it.
	"Cap", "Start", "Leases", "LeasesHandler", "Peak", "PeakPath", "StartPath",
	// The brokers' route a node agent on Kubernetes reads its node's
	// running leases' pods from, to hold each pod at its memory. It runs
	// and stops nothing: the cluster runs the pod, and memory.high slows a
	// pod, never ends it.
	"PodLeases", "Pods", "PodsHandler", "PodsPath",
	// Which pods run steps, as the cluster says and not the brokers, so that
	// the agent holds no other. It only lists them.
	"StepPods", "KubeStepPods", "KubeStepPods.UIDs", "ErrNoStepPods",
	// Capping a step holds it at its memory cap; it never stops it. The
	// least cap the agent writes, whatever the broker answers, keeps a
	// step from being held at a crawl; it runs and stops nothing.
	"ErrNoCgroups", "DefaultMinCap",
	// The brokers' refusal of a call the agent made.
	"RefusedError", "RefusedError.Error",
	// The one request the agent's socket takes: cap the process asking,
	// itself, which the kernel names, under its lease. It names no
	// process and no command.
	"CapAnswer", "CapRequest",
}

// sources parses the package's own files, not its tests.
func sources(t *testing.T) (*token.FileSet, map[string]*ast.File) {
	t.Helper()
	fset := token.NewFileSet()
	names, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]*ast.File{}
	for _, name := range names {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		b, err := os.ReadFile(name) //nolint:gosec // the package's own files
		if err != nil {
			t.Fatal(err)
		}
		f, err := parser.ParseFile(fset, name, b, parser.SkipObjectResolution)
		if err != nil {
			t.Fatal(err)
		}
		files[name] = f
	}
	return fset, files
}

// The node agent's API is the list above and nothing more: no call that
// runs a command or stops a step can come in unseen.
func TestTheNodeAgentsAPIIsListed(t *testing.T) {
	_, files := sources(t)
	var got []string
	for _, f := range files {
		for _, d := range f.Decls {
			switch d := d.(type) {
			case *ast.FuncDecl:
				if !d.Name.IsExported() {
					continue
				}
				name := d.Name.Name
				if d.Recv != nil {
					typ := d.Recv.List[0].Type
					if s, ok := typ.(*ast.StarExpr); ok {
						typ = s.X
					}
					name = typ.(*ast.Ident).Name + "." + name
				}
				got = append(got, name)
			case *ast.GenDecl:
				for _, s := range d.Specs {
					switch s := s.(type) {
					case *ast.TypeSpec:
						if s.Name.IsExported() {
							got = append(got, s.Name.Name)
						}
					case *ast.ValueSpec:
						for _, n := range s.Names {
							if n.IsExported() {
								got = append(got, n.Name)
							}
						}
					}
				}
			}
		}
	}
	slices.Sort(got)
	got = slices.Compact(got)
	for _, name := range got {
		if !slices.Contains(nodeAPI, name) {
			t.Errorf("the node agent offers %s, which is not on its list: add it only if it neither runs "+
				"nor stops anything on anyone's behalf", name)
		}
	}
	for _, name := range nodeAPI {
		if !slices.Contains(got, name) {
			t.Errorf("%s is listed but gone: take it off the list", name)
		}
	}
}

// The node agent takes one request, on a local unix socket: to cap the
// process that asks. It serves nothing else, so nobody, the brokers
// included, can reach it to ask it to run or stop anything. It runs one
// program, nvidia-smi, with GPUQuery's fixed arguments, and signals, kills
// or starts no process.
func TestTheNodeAgentRunsAndStopsNothing(t *testing.T) {
	fset, files := sources(t)
	forbidden := map[string][]string{
		"net":      {"Listen", "ListenTCP", "ListenUnix", "ListenPacket", "ListenConfig"},
		"net/http": {"ListenAndServe", "ListenAndServeTLS", "Serve", "ServeTLS", "Server"},
		"os":       {"StartProcess", "FindProcess", "Process"},
		"syscall":  {"Kill", "Exec", "ForkExec", "StartProcess"},
		"unix":     {"Kill", "Tgkill", "Exec", "PidfdSendSignal"},
	}
	allowed := map[string]bool{
		"meter_linux.go:exec.CommandContext": true, // nvidia-smi, fixed arguments
		"meter.go:exec.LookPath":             true, // finding nvidia-smi
		"capsock.go:net.ListenConfig":        true, // the cap socket, unix only: see below
	}
	for name, f := range files {
		ast.Inspect(f, func(n ast.Node) bool {
			sel, ok := n.(*ast.SelectorExpr)
			if !ok {
				return true
			}
			pkg, ok := sel.X.(*ast.Ident)
			if !ok {
				return true
			}
			key := name + ":" + pkg.Name + "." + sel.Sel.Name
			for p, names := range forbidden {
				if pkg.Name == filepath.Base(p) && slices.Contains(names, sel.Sel.Name) && !allowed[key] {
					t.Errorf("%s uses %s.%s", fset.Position(sel.Pos()), pkg.Name, sel.Sel.Name)
				}
			}
			if pkg.Name == "exec" && !allowed[key] {
				t.Errorf("%s uses exec.%s: the node agent runs nvidia-smi and nothing else", fset.Position(sel.Pos()), sel.Sel.Name)
			}
			return true
		})
	}
	// The one socket it opens is a unix socket.
	ast.Inspect(files["capsock.go"], func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "Listen" {
			if len(call.Args) != 3 {
				t.Errorf("%s: Listen with %d arguments", fset.Position(call.Pos()), len(call.Args))
			} else if lit, ok := call.Args[1].(*ast.BasicLit); !ok || lit.Value != `"unix"` {
				t.Errorf("%s: the agent listens on something other than a unix socket", fset.Position(call.Pos()))
			}
		}
		return true
	})
	// The one program it runs gets the fixed query and nothing from
	// outside.
	var calls int
	ast.Inspect(files["meter_linux.go"], func(n ast.Node) bool {
		call, ok := n.(*ast.CallExpr)
		if !ok {
			return true
		}
		if sel, ok := call.Fun.(*ast.SelectorExpr); ok && sel.Sel.Name == "CommandContext" {
			calls++
			if len(call.Args) != 3 || !isSelector(call.Args[1], "m", "GPUTool") || call.Ellipsis == token.NoPos ||
				!isIdent(call.Args[2], "GPUQuery") {
				t.Errorf("%s: exec.CommandContext is not (ctx, m.GPUTool, GPUQuery...)", fset.Position(call.Pos()))
			}
		}
		return true
	})
	if calls != 1 {
		t.Errorf("meter_linux.go runs %d programs, want nvidia-smi alone", calls)
	}
}

func isSelector(e ast.Expr, x, sel string) bool {
	s, ok := e.(*ast.SelectorExpr)
	return ok && isIdent(s.X, x) && s.Sel.Name == sel
}

func isIdent(e ast.Expr, name string) bool {
	id, ok := e.(*ast.Ident)
	return ok && id.Name == name
}
