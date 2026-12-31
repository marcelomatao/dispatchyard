package learning

import (
	"encoding/json"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/learned"
)

func TestDescribe(t *testing.T) {
	size := learned.Value{Data: json.RawMessage(`{"memory_bytes":1610612736,"disk_bytes":5368709120}`)}
	if got := Describe("sizes", size); got != "1.5 GiB of memory and 5.0 GiB of disk" {
		t.Errorf("a size: %q", got)
	}
	pace := learned.Value{Data: json.RawMessage(`{"slowness":1.5,"failed":0.25}`)}
	if got := Describe("placement", pace); got != "1.50 times the usual time, and 25% more of them fail" {
		t.Errorf("a pace: %q", got)
	}
	if got := Describe("models", learned.Value{Data: json.RawMessage(`{"succeeded":9,"failed":1}`)}); got != "9 calls succeeded and 1 failed" {
		t.Errorf("a record: %q", got)
	}
	if got := Describe("changes", learned.Value{Data: json.RawMessage(`{"median":40,"p95":300,"per_accepted":35}`)}); got != "40 lines in the middle one, and 95% within 300; 35 lines for each that succeeded" {
		t.Errorf("a usual change: %q", got)
	}
	if got := Describe("models", learned.Value{Data: json.RawMessage(`{"succeeded":9,"failed":1,"high":{"succeeded":2,"failed":0}}`)}); got != "9 calls succeeded and 1 failed; of level C and D, 2 and 0" {
		t.Errorf("a record with calls of level C and D: %q", got)
	}
	if got := Describe("quota", learned.Value{Data: json.RawMessage(`{"an_hour":1200}`)}); got != "1200 used in an hour" {
		t.Errorf("a rate: %q", got)
	}
	for loop, data := range map[string]string{"sizes": `7`, "placement": `[]`, "another": `{"n":1}`} {
		if got := Describe(loop, learned.Value{Data: json.RawMessage(data)}); got != data {
			t.Errorf("%s: %q, want its data", loop, got)
		}
	}
}
