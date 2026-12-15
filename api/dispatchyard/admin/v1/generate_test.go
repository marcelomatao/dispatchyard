//go:build integration

package adminv1_test

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

// TestIntegrationGeneratedFilesAreCurrent runs the same generators as `make
// generate` into a temp dir and checks the committed files match, so the
// OpenAPI file and the Go code never drift from admin.proto and
// admin_http.yaml. It needs protoc and its plugins; where they are not
// installed (CI does not install them) it skips, and
// TestOpenAPIListsEveryRoute still checks the committed OpenAPI file.
func TestIntegrationGeneratedFilesAreCurrent(t *testing.T) {
	for _, tool := range []string{
		"protoc", "protoc-gen-go", "protoc-gen-go-grpc",
		"protoc-gen-grpc-gateway", "protoc-gen-openapiv2",
	} {
		if _, err := exec.LookPath(tool); err != nil {
			t.Skipf("%s is not on PATH, so the generated files cannot be compared; install it to run this check", tool)
		}
	}
	apiDir, err := filepath.Abs("../../..")
	if err != nil {
		t.Fatal(err)
	}
	const (
		proto = "dispatchyard/admin/v1/admin.proto"
		rules = "dispatchyard/admin/v1/admin_http.yaml"
	)
	out := t.TempDir()
	cmd := exec.CommandContext(t.Context(), "protoc", "-I", ".",
		"--go_out="+out, "--go_opt=paths=source_relative",
		"--go-grpc_out="+out, "--go-grpc_opt=paths=source_relative",
		"--grpc-gateway_out="+out,
		"--grpc-gateway_opt=paths=source_relative,grpc_api_configuration="+rules,
		"--openapiv2_out="+out, "--openapiv2_opt=grpc_api_configuration="+rules,
		proto)
	cmd.Dir = apiDir
	if msg, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("protoc: %v\n%s", err, msg)
	}
	for _, name := range []string{
		"admin.pb.go", "admin_grpc.pb.go", "admin.pb.gw.go", "admin.swagger.json",
	} {
		want, err := os.ReadFile(filepath.Join(out, "dispatchyard/admin/v1", name))
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(got, want) {
			t.Errorf("%s differs from what generation gives; run `make generate` and commit the result", name)
		}
	}
}
