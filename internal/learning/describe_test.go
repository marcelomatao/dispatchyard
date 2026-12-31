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
	for loop, data := range map[string]string{"sizes": `7`, "another": `{"n":1}`} {
		if got := Describe(loop, learned.Value{Data: json.RawMessage(data)}); got != data {
			t.Errorf("%s: %q, want its data", loop, got)
		}
	}
}
