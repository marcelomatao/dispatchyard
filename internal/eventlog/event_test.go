package eventlog

import (
	"bytes"
	"errors"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"
	"time"
)

// randomEvent builds a valid event from r, with every field filled in a way
// that varies between calls, including empty optional fields.
func randomEvent(r *rand.Rand) Event {
	str := func(n int) string {
		var b strings.Builder
		for range r.IntN(n + 1) {
			b.WriteRune(rune(32 + r.IntN(0x2000)))
		}
		return b.String()
	}
	data := make([]byte, r.IntN(64))
	for i := range data {
		data[i] = byte(r.Uint32())
	}
	var prev, own Hash
	for i := range prev {
		prev[i], own[i] = byte(r.Uint32()), byte(r.Uint32())
	}
	return Event{
		ID:              "ev-" + str(12) + "x",
		Source:          "/broker/" + str(8),
		Type:            "dev.dispatchyard.test." + str(6),
		Subject:         str(10),
		Time:            time.Unix(r.Int64N(1<<40), r.Int64N(1e9)).UTC(),
		DataContentType: "application/json",
		Data:            data,
		Customer:        CustomerID("c-" + string(rune('a'+r.IntN(26)))),
		Actor:           str(10) + "a",
		Seq:             r.Uint64N(1<<62) + 1,
		PrevHash:        prev,
		Hash:            own,
		SchemaVersion:   uint32(r.IntN(9) + 1),
	}
}

func TestCanonicalRoundTrip(t *testing.T) {
	r := rand.New(rand.NewPCG(1, 2))
	for i := range 2000 {
		e := randomEvent(r)
		b := e.MarshalCanonical()
		got, err := UnmarshalCanonical(b)
		if err != nil {
			t.Fatalf("event %d: decode: %v", i, err)
		}
		if !reflect.DeepEqual(normal(got), normal(e)) {
			t.Fatalf("event %d: round trip changed it:\n got %+v\nwant %+v", i, got, e)
		}
		if again := got.MarshalCanonical(); !bytes.Equal(again, b) {
			t.Fatalf("event %d: encoding is not stable", i)
		}
	}
}

// normal makes nil and empty data compare equal.
func normal(e Event) Event {
	if len(e.Data) == 0 {
		e.Data = nil
	}
	return e
}

func TestCanonicalDiffersWhenAnyFieldDiffers(t *testing.T) {
	base := randomEvent(rand.New(rand.NewPCG(3, 4)))
	changes := map[string]func(*Event){
		"id":           func(e *Event) { e.ID += "1" },
		"source":       func(e *Event) { e.Source += "1" },
		"type":         func(e *Event) { e.Type += "1" },
		"subject":      func(e *Event) { e.Subject += "1" },
		"time":         func(e *Event) { e.Time = e.Time.Add(time.Nanosecond) },
		"content type": func(e *Event) { e.DataContentType = "text/plain" },
		"data":         func(e *Event) { e.Data = append(e.Data, 0) },
		"customer":     func(e *Event) { e.Customer += "1" },
		"actor":        func(e *Event) { e.Actor += "1" },
		"seq":          func(e *Event) { e.Seq++ },
		"prev hash":    func(e *Event) { e.PrevHash[0]++ },
		"hash":         func(e *Event) { e.Hash[31]++ },
		"schema":       func(e *Event) { e.SchemaVersion++ },
		// Moving a byte from one field to the next must not give the same bytes.
		"boundary": func(e *Event) { e.ID, e.Source = e.ID+e.Source[:1], e.Source[1:] },
	}
	want := base.MarshalCanonical()
	for name, change := range changes {
		t.Run(name, func(t *testing.T) {
			e := base
			e.Data = bytes.Clone(base.Data)
			change(&e)
			if bytes.Equal(e.MarshalCanonical(), want) {
				t.Errorf("changing %s left the canonical bytes the same", name)
			}
		})
	}
}

func TestUnmarshalCanonicalRejectsDamage(t *testing.T) {
	good := randomEvent(rand.New(rand.NewPCG(5, 6))).MarshalCanonical()
	tests := map[string][]byte{
		"empty":         nil,
		"wrong magic":   append([]byte("XXXX"), good[4:]...),
		"truncated":     good[:len(good)-1],
		"trailing byte": append(bytes.Clone(good), 0),
	}
	for name, b := range tests {
		t.Run(name, func(t *testing.T) {
			if _, err := UnmarshalCanonical(b); !errors.Is(err, ErrMalformed) {
				t.Errorf("got %v, want ErrMalformed", err)
			}
		})
	}
}

func FuzzUnmarshalCanonical(f *testing.F) {
	r := rand.New(rand.NewPCG(7, 8))
	for range 8 {
		f.Add(randomEvent(r).MarshalCanonical())
	}
	f.Add([]byte("DYE1"))
	f.Fuzz(func(t *testing.T, b []byte) {
		e, err := UnmarshalCanonical(b)
		if err != nil {
			return
		}
		// Anything that decodes must encode back to the same bytes.
		if !bytes.Equal(e.MarshalCanonical(), b) {
			t.Fatalf("decoded %q but it encodes differently", b)
		}
	})
}

func TestValidate(t *testing.T) {
	good := randomEvent(rand.New(rand.NewPCG(9, 10)))
	if err := good.Validate(); err != nil {
		t.Fatalf("a random event is valid, got %v", err)
	}
	long := strings.Repeat("x", MaxFieldSize+1)
	tests := map[string]func(*Event){
		"no id":         func(e *Event) { e.ID = "" },
		"no source":     func(e *Event) { e.Source = "" },
		"no type":       func(e *Event) { e.Type = "" },
		"no customer":   func(e *Event) { e.Customer = "" },
		"no actor":      func(e *Event) { e.Actor = "" },
		"no time":       func(e *Event) { e.Time = time.Time{} },
		"schema 0":      func(e *Event) { e.SchemaVersion = 0 },
		"long id":       func(e *Event) { e.ID = long },
		"long subject":  func(e *Event) { e.Subject = long },
		"long actor":    func(e *Event) { e.Actor = long },
		"long type":     func(e *Event) { e.DataContentType = long },
		"too much data": func(e *Event) { e.Data = make([]byte, MaxDataSize+1) },
	}
	for name, change := range tests {
		t.Run(name, func(t *testing.T) {
			e := good
			change(&e)
			if err := e.Validate(); !errors.Is(err, ErrInvalid) {
				t.Errorf("got %v, want ErrInvalid", err)
			}
		})
	}
	e := good
	e.Subject, e.Data = strings.Repeat("x", MaxFieldSize), make([]byte, MaxDataSize)
	if err := e.Validate(); err != nil {
		t.Errorf("fields exactly at their limits are valid, got %v", err)
	}
}
