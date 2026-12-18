package answer

import (
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	mcpv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v1"
	mcpv2 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v2"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
)

// The blocker an agent reads back from its wire form is the one the answer
// covers: an answer to the original verifies against it.
func TestBlockerWireRoundTripVerifies(t *testing.T) {
	s := testSigner(t)
	a := mustSign(t, s, testRequest(), testNow)
	b := testBlocker()
	data, err := json.Marshal(BlockerWireOf(b))
	if err != nil {
		t.Fatal(err)
	}
	var w BlockerWire
	if err := json.Unmarshal(data, &w); err != nil {
		t.Fatal(err)
	}
	got, err := ParseBlockerWire(b.ID, w)
	if err != nil {
		t.Fatal(err)
	}
	if FingerprintOf(got) != FingerprintOf(b) {
		t.Errorf("the read-back blocker's fingerprint differs: %+v", got)
	}
	if got.Evidence[0].SeenAt.Nanosecond() != b.Evidence[0].SeenAt.Nanosecond() {
		t.Errorf("seen_at lost its nanoseconds: %s", w.Evidence[0].SeenAt)
	}
	keys, err := NewKeys(s.PublicKey())
	if err != nil {
		t.Fatal(err)
	}
	wa, err := ParseWire(a.Wire())
	if err != nil {
		t.Fatal(err)
	}
	if err := Verify(wa, got, testNow, keys); err != nil {
		t.Errorf("Verify against the wire blocker: %v", err)
	}
}

func TestBlockerWireLeavesOutWhatIsNotThere(t *testing.T) {
	b := testBlocker()
	b.Options, b.Evidence = nil, []blocker.Evidence{{SeenAt: testNow, Text: "seen"}}
	data, err := json.Marshal(BlockerWireOf(b))
	if err != nil {
		t.Fatal(err)
	}
	for _, absent := range []string{`"options"`, `"source"`} {
		if strings.Contains(string(data), absent) {
			t.Errorf("%s is in %s", absent, data)
		}
	}
	got, err := ParseBlockerWire(b.ID, BlockerWireOf(b))
	if err != nil || got.Options != nil || got.Evidence[0].Source != "" {
		t.Errorf("ParseBlockerWire = %+v, %v", got, err)
	}
}

func TestParseBlockerWireRefuses(t *testing.T) {
	b := testBlocker()
	cases := map[string]struct {
		change func(*BlockerWire)
		want   error
	}{
		"no customer":         {func(w *BlockerWire) { w.Customer = "" }, ErrMalformed},
		"bad level":           {func(w *BlockerWire) { w.Level = "E" }, ErrMalformed},
		"no question":         {func(w *BlockerWire) { w.Question = "" }, ErrMalformed},
		"no holds_up":         {func(w *BlockerWire) { w.HoldsUp = "" }, ErrMalformed},
		"bad seen_at":         {func(w *BlockerWire) { w.Evidence[0].SeenAt = "yesterday" }, ErrMalformed},
		"no evidence text":    {func(w *BlockerWire) { w.Evidence[1].Text = "" }, ErrMalformed},
		"empty option":        {func(w *BlockerWire) { w.Options[1] = "" }, ErrMalformed},
		"upper-case hex":      {func(w *BlockerWire) { w.Fingerprint = strings.ToUpper(w.Fingerprint) }, ErrMalformed},
		"short fingerprint":   {func(w *BlockerWire) { w.Fingerprint = w.Fingerprint[:62] }, ErrMalformed},
		"changed question":    {func(w *BlockerWire) { w.Question = "Deploy to prod?" }, ErrChangedBlocker},
		"other customer":      {func(w *BlockerWire) { w.Customer = "globex" }, ErrChangedBlocker},
		"moved seen_at":       {func(w *BlockerWire) { w.Evidence[1].SeenAt = time.Time{}.Format(time.RFC3339Nano) }, ErrChangedBlocker},
		"another fingerprint": {func(w *BlockerWire) { w.Fingerprint = strings.Repeat("0", 64) }, ErrChangedBlocker},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			w := BlockerWireOf(b)
			w.Options = slices.Clone(w.Options)
			w.Evidence = slices.Clone(w.Evidence)
			c.change(&w)
			if _, err := ParseBlockerWire(b.ID, w); !errors.Is(err, c.want) {
				t.Errorf("ParseBlockerWire: %v, want %v", err, c.want)
			}
		})
	}
	if _, err := ParseBlockerWire("blk_2", BlockerWireOf(b)); !errors.Is(err, ErrChangedBlocker) {
		t.Errorf("another blocker id: %v, want ErrChangedBlocker", err)
	}
}

// BlockerWire has the fields of version 2's blocker object, and leaves out
// exactly the ones the schema does not require.
func TestBlockerWireMatchesThePublishedSchema(t *testing.T) {
	type object struct {
		Properties map[string]json.RawMessage `json:"properties"`
		Required   []string                   `json:"required"`
		Items      *struct {
			Properties map[string]json.RawMessage `json:"properties"`
			Required   []string                   `json:"required"`
		} `json:"items"`
	}
	var out struct {
		Properties map[string]object `json:"properties"`
	}
	tools, err := mcpv2.Changed()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(tools, func(tool mcpv1.Tool) bool { return tool.Name == "wait_for_answer" })
	if i < 0 {
		t.Fatal("no wait_for_answer tool in version 2")
	}
	if err := json.Unmarshal(tools[i].Output, &out); err != nil {
		t.Fatal(err)
	}
	var evidence object
	if err := json.Unmarshal(out.Properties["blocker"].Properties["evidence"], &evidence); err != nil {
		t.Fatal(err)
	}
	check := func(name string, typ reflect.Type, props map[string]json.RawMessage, required []string) {
		t.Helper()
		var fields, req, want []string
		for f := range typ.Fields() {
			n, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
			fields = append(fields, n)
			if opts != "omitempty" {
				req = append(req, n)
			}
		}
		for n := range props {
			want = append(want, n)
		}
		required = slices.Clone(required)
		for _, s := range [][]string{fields, req, want, required} {
			slices.Sort(s)
		}
		if !slices.Equal(fields, want) || !slices.Equal(req, required) {
			t.Errorf("%s has fields %v (required %v); the schema %v (required %v)", name, fields, req, want, required)
		}
	}
	blk := out.Properties["blocker"]
	check("BlockerWire", reflect.TypeFor[BlockerWire](), blk.Properties, blk.Required)
	check("EvidenceWire", reflect.TypeFor[EvidenceWire](), evidence.Items.Properties, evidence.Items.Required)
}
