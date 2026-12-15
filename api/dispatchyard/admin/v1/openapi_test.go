package adminv1_test

import (
	"encoding/json"
	"os"
	"testing"
)

// TestOpenAPIListsEveryRoute reads the committed OpenAPI file and checks it
// documents each admin call at the route admin_http.yaml gives it.
func TestOpenAPIListsEveryRoute(t *testing.T) {
	raw, err := os.ReadFile("admin.swagger.json")
	if err != nil {
		t.Fatal(err)
	}
	var doc struct {
		Swagger string `json:"swagger"`
		Paths   map[string]map[string]struct {
			OperationID string `json:"operationId"`
		} `json:"paths"`
	}
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("parse admin.swagger.json: %v", err)
	}
	if doc.Swagger != "2.0" {
		t.Errorf("swagger %q, want 2.0", doc.Swagger)
	}
	want := map[string]string{
		"/v1/health":  "AdminService_Health",
		"/v1/version": "AdminService_Version",
	}
	for path, op := range want {
		if got := doc.Paths[path]["get"].OperationID; got != op {
			t.Errorf("GET %s has operation %q, want %q", path, got, op)
		}
	}
	if len(doc.Paths) != len(want) {
		t.Errorf("the file lists %d paths, want %d: %v", len(doc.Paths), len(want), doc.Paths)
	}
}
