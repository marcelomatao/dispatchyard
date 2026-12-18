package cli

import (
	"fmt"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
)

func TestCustomersCreateAndList(t *testing.T) {
	f := &fakeAdmin{customerList: []*adminv1.Customer{{Id: "acme", Configured: true}}}
	sock := serveSocket(t, f)

	code, out, errOut := runCLI(t, "customers", "create", "globex", "--socket", sock)
	if code != 0 || out != "Created customer globex.\n" {
		t.Fatalf("customers create: exit %d, %q, %s", code, out, errOut)
	}
	code, _, errOut = runCLI(t, "customers", "create", "globex", "--socket", sock)
	if code != 1 || !strings.Contains(errOut, "exists already") {
		t.Errorf("customers create of an existing customer: exit %d, %q", code, errOut)
	}

	code, out, errOut = runCLI(t, "customers", "list", "--socket", sock)
	if code != 0 {
		t.Fatalf("customers list: exit %d, %s", code, errOut)
	}
	row := func(id, source, created, by string) string {
		return fmt.Sprintf("%-8s%-10s%-21s%s\n", id, source, created, by)
	}
	want := row("ID", "SOURCE", "CREATED", "BY") +
		row("acme", "settings", "-", "-") +
		row("globex", "created", shown(raisedAt), "adam@example.test")
	if out != want {
		t.Errorf("customers list printed\n%q\nwant\n%q", out, want)
	}

	code, out, _ = runCLI(t, "customers", "list", "--socket", sock, "--json")
	if code != 0 || !strings.Contains(out, `"id": "globex"`) || !strings.Contains(out, `"configured": true`) {
		t.Errorf("customers list --json: exit %d\n%s", code, out)
	}
	if code, _, errOut := runCLI(t, "customers", "create", "--socket", sock); code != 2 || !strings.Contains(errOut, "name the NAME") {
		t.Errorf("customers create with no name: exit %d, %q", code, errOut)
	}
}

// Only admins create or list customers: a local broker's owner is an
// operator, and is told so.
func TestCustomersRefused(t *testing.T) {
	f := &fakeAdmin{err: status.Error(codes.PermissionDenied, "admins only")}
	sock := serveSocket(t, f)
	for _, args := range [][]string{{"customers", "create", "globex"}, {"customers", "list"}} {
		code, out, errOut := runCLI(t, append(args, "--socket", sock)...)
		if code != 1 || out != "" || !strings.Contains(errOut, "the broker refused: admins only") {
			t.Errorf("%v: exit %d, %q, %q", args, code, out, errOut)
		}
	}
}
