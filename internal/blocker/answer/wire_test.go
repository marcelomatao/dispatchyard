package answer

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	mcpv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/mcp/v1"
)

func TestWireRoundTrip(t *testing.T) {
	answers := map[string]Answer{
		"option and text": mustSign(t, testSigner(t), testRequest(), testNow),
		"text only": func() Answer {
			req := testRequest()
			req.Option = ""
			return mustSign(t, testSigner(t), req, testNow)
		}(),
		"option only": func() Answer {
			req := testRequest()
			req.Text = ""
			return mustSign(t, testSigner(t), req, testNow)
		}(),
	}
	for name, a := range answers {
		t.Run(name, func(t *testing.T) {
			data, err := json.Marshal(a.Wire())
			if err != nil {
				t.Fatal(err)
			}
			var w Wire
			if err := json.Unmarshal(data, &w); err != nil {
				t.Fatal(err)
			}
			got, err := ParseWire(w)
			if err != nil {
				t.Fatal(err)
			}
			if !equalAnswers(got, a) {
				t.Errorf("ParseWire(Wire()) =\n%+v\nwant\n%+v", got, a)
			}
		})
	}
}

func TestWireLeavesOutAnEmptyOptionOrText(t *testing.T) {
	req := testRequest()
	req.Option = ""
	data, err := json.Marshal(mustSign(t, testSigner(t), req, testNow).Wire())
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"option"`) {
		t.Errorf("an empty option is sent: %s", data)
	}
}

// The token starts with its version and is unpadded base64url.
func TestWireSignatureIsAToken(t *testing.T) {
	sig := mustSign(t, testSigner(t), testRequest(), testNow).Wire().Signature
	payload, ok := strings.CutPrefix(sig, tokenPrefix)
	if tokenPrefix != "dya1." || !ok {
		t.Fatalf("signature %q does not start with dya1.", sig)
	}
	if _, err := base64.RawURLEncoding.Strict().DecodeString(payload); err != nil {
		t.Errorf("the token's payload is not unpadded base64url: %v", err)
	}
}

func TestParseWireRefuses(t *testing.T) {
	good := mustSign(t, testSigner(t), testRequest(), testNow)
	token := func(change func(*Answer)) string {
		a := good
		change(&a)
		return a.Wire().Signature
	}
	payload := func(change func([]byte) []byte) string {
		b, err := base64.RawURLEncoding.DecodeString(strings.TrimPrefix(good.Wire().Signature, tokenPrefix))
		if err != nil {
			t.Fatal(err)
		}
		return tokenPrefix + base64.RawURLEncoding.EncodeToString(change(b))
	}
	tests := map[string]func(*Wire){
		"no level":                func(w *Wire) { w.Level = "" },
		"unknown level":           func(w *Wire) { w.Level = "E" },
		"neither option nor text": func(w *Wire) { w.Option, w.Text = "", "" },
		"option too long":         func(w *Wire) { w.Option = strings.Repeat("o", MaxOptionLen+1) },
		"text too long":           func(w *Wire) { w.Text = strings.Repeat("t", MaxTextLen+1) },
		"no answered_by":          func(w *Wire) { w.AnsweredBy = "" },
		"time with a fraction":    func(w *Wire) { w.AnsweredAt = "2026-12-18T10:00:00.5Z" },
		"time with an offset":     func(w *Wire) { w.ExpiresAt = "2026-12-19T11:00:00+01:00" },
		"time not a time":         func(w *Wire) { w.ExpiresAt = "tomorrow" },
		"no signature":            func(w *Wire) { w.Signature = "" },
		"token of another version": func(w *Wire) {
			w.Signature = "dya2." + strings.TrimPrefix(w.Signature, tokenPrefix)
		},
		"token too long":   func(w *Wire) { w.Signature += strings.Repeat("A", MaxTokenLen) },
		"token padded":     func(w *Wire) { w.Signature += "==" },
		"token not base64": func(w *Wire) { w.Signature += "*" },
		// Go's base64 decoders skip CR and LF, so a token with a line break
		// would read as the same answer written another way.
		"token with a line feed":       func(w *Wire) { w.Signature = w.Signature[:20] + "\n" + w.Signature[20:] },
		"token with a carriage return": func(w *Wire) { w.Signature = w.Signature[:20] + "\r" + w.Signature[20:] },
		"token truncated":              func(w *Wire) { w.Signature = payload(func(b []byte) []byte { return b[:len(b)-1] }) },
		"bytes after the token": func(w *Wire) {
			w.Signature = payload(func(b []byte) []byte { return append(b, 0, 0, 0, 0) })
		},
		"short signature": func(w *Wire) {
			w.Signature = token(func(a *Answer) { a.Signature = a.Signature[:63] })
		},
		"bad key id":     func(w *Wire) { w.Signature = token(func(a *Answer) { a.KeyID = "key-1" }) },
		"no blocker id":  func(w *Wire) { w.Signature = token(func(a *Answer) { a.BlockerID = "" }) },
		"no customer":    func(w *Wire) { w.Signature = token(func(a *Answer) { a.Customer = "" }) },
		"unknown kind":   func(w *Wire) { w.Signature = token(func(a *Answer) { a.By.Kind = 9 }) },
		"unknown method": func(w *Wire) { w.Signature = token(func(a *Answer) { a.SignIn.Method = 9 }) },
		"no max level":   func(w *Wire) { w.Signature = token(func(a *Answer) { a.By.MaxLevel = 0 }) },
		"no issuer":      func(w *Wire) { w.Signature = token(func(a *Answer) { a.By.Issuer = "" }) },
		"no subject":     func(w *Wire) { w.Signature = token(func(a *Answer) { a.By.Subject = "" }) },
		"sign-in time with a fraction": func(w *Wire) {
			w.Signature = payload(func(b []byte) []byte {
				var f []string
				for len(b) > 0 {
					var s string
					s, b, _ = cutStr(b)
					f = append(f, s)
				}
				f[9] = "2026-12-18T09:50:00.000Z"
				var out []byte
				for _, s := range f {
					out = appendStr(out, s)
				}
				return out
			})
		},
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			w := good.Wire()
			change(&w)
			if _, err := ParseWire(w); !errors.Is(err, ErrMalformed) {
				t.Errorf("ParseWire: %v, want ErrMalformed", err)
			}
		})
	}
}

// The wire form is the answer object of version 1 of wait_for_answer's
// output: the same fields, the same required ones and the same limits.
func TestWireMatchesThePublishedSchema(t *testing.T) {
	var out struct {
		Properties map[string]struct {
			Properties map[string]struct {
				MaxLength int `json:"maxLength"`
			} `json:"properties"`
			Required []string `json:"required"`
		} `json:"properties"`
	}
	tools, err := mcpv1.Tools()
	if err != nil {
		t.Fatal(err)
	}
	i := slices.IndexFunc(tools, func(tool mcpv1.Tool) bool { return tool.Name == "wait_for_answer" })
	if i < 0 {
		t.Fatal("no wait_for_answer tool")
	}
	if err := json.Unmarshal(tools[i].Output, &out); err != nil {
		t.Fatal(err)
	}
	schema := out.Properties["answer"]
	var fields, required []string
	wt := reflect.TypeFor[Wire]()
	for f := range wt.Fields() {
		name, opts, _ := strings.Cut(f.Tag.Get("json"), ",")
		fields = append(fields, name)
		if opts != "omitempty" {
			required = append(required, name)
		}
	}
	var want []string
	for name := range schema.Properties {
		want = append(want, name)
	}
	slices.Sort(fields)
	slices.Sort(want)
	slices.Sort(required)
	slices.Sort(schema.Required)
	if !slices.Equal(fields, want) || !slices.Equal(required, schema.Required) {
		t.Errorf("Wire has fields %v (required %v); the schema %v (required %v)", fields, required, want, schema.Required)
	}
	limits := map[string]int{
		"option": MaxOptionLen, "text": MaxTextLen, "answered_by": MaxNameLen,
		"signature": MaxTokenLen, "answered_at": 64, "expires_at": 64,
	}
	for name, limit := range limits {
		if got := schema.Properties[name].MaxLength; got != limit {
			t.Errorf("%s: the schema's maxLength is %d, the package's %d", name, got, limit)
		}
	}
}
