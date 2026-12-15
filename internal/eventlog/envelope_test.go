package eventlog

import (
	"bytes"
	"errors"
	"math/rand/v2"
	"testing"

	"google.golang.org/protobuf/proto"

	eventv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/event/v1"
)

// TestEnvelopeRoundTrip checks that an event survives the trip through the
// version 1 protobuf envelope and its wire format with every field intact.
func TestEnvelopeRoundTrip(t *testing.T) {
	r := rand.New(rand.NewPCG(3, 4))
	for i := range 2000 {
		e := randomEvent(r)
		wire, err := proto.Marshal(e.ToProto())
		if err != nil {
			t.Fatalf("event %d: marshal: %v", i, err)
		}
		var pb eventv1.Event
		if err := proto.Unmarshal(wire, &pb); err != nil {
			t.Fatalf("event %d: unmarshal: %v", i, err)
		}
		got, err := FromProto(&pb)
		if err != nil {
			t.Fatalf("event %d: FromProto: %v", i, err)
		}
		if !bytes.Equal(got.MarshalCanonical(), e.MarshalCanonical()) {
			t.Fatalf("event %d changed in the round trip:\n got %+v\nwant %+v", i, got, e)
		}
		if got.ComputeHash() != e.ComputeHash() {
			t.Fatalf("event %d: hash changed in the round trip", i)
		}
	}
}

func TestFromProtoRefusesBadHashes(t *testing.T) {
	good := randomEvent(rand.New(rand.NewPCG(5, 6))).ToProto()
	for name, change := range map[string]func(*eventv1.Event){
		"short hash":      func(pb *eventv1.Event) { pb.Hash = pb.Hash[:31] },
		"long prev hash":  func(pb *eventv1.Event) { pb.PrevHash = append(pb.PrevHash, 0) },
		"empty hash":      func(pb *eventv1.Event) { pb.Hash = nil },
		"empty prev hash": func(pb *eventv1.Event) { pb.PrevHash = nil },
	} {
		t.Run(name, func(t *testing.T) {
			pb, _ := proto.Clone(good).(*eventv1.Event)
			change(pb)
			if _, err := FromProto(pb); !errors.Is(err, ErrMalformed) {
				t.Fatalf("FromProto = %v, want ErrMalformed", err)
			}
		})
	}
	if _, err := FromProto(nil); !errors.Is(err, ErrMalformed) {
		t.Fatalf("FromProto(nil) = %v, want ErrMalformed", err)
	}
}

// Text fields go on the wire as protobuf strings, which must be UTF-8, so an
// event that is not cannot be sent and may not go in the log.
func TestValidateRefusesInvalidUTF8(t *testing.T) {
	e := randomEvent(rand.New(rand.NewPCG(7, 8)))
	e.Subject = "bad \xff byte"
	if err := e.Validate(); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Validate = %v, want ErrInvalid", err)
	}
}
