package eventlog

import (
	"fmt"
	"time"

	"google.golang.org/protobuf/types/known/timestamppb"

	eventv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/event/v1"
)

// ToProto returns the event as version 1 of the protobuf envelope in
// api/dispatchyard/event/v1, the form it takes on the wire and in the API.
func (e Event) ToProto() *eventv1.Event {
	return &eventv1.Event{
		Id:              e.ID,
		Source:          e.Source,
		Type:            e.Type,
		Subject:         e.Subject,
		Time:            timestamppb.New(e.Time),
		DataContentType: e.DataContentType,
		Data:            e.Data,
		Customer:        string(e.Customer),
		Actor:           e.Actor,
		Seq:             e.Seq,
		PrevHash:        e.PrevHash[:],
		Hash:            e.Hash[:],
		SchemaVersion:   e.SchemaVersion,
	}
}

// FromProto returns the event a version 1 envelope carries. Both hashes must be
// exactly 32 bytes, or it returns ErrMalformed. It does not check the event
// itself: Validate and VerifyChain do that.
func FromProto(pb *eventv1.Event) (Event, error) {
	if pb == nil {
		return Event{}, fmt.Errorf("%w: no envelope", ErrMalformed)
	}
	var prev, own Hash
	if len(pb.GetPrevHash()) != len(prev) || len(pb.GetHash()) != len(own) {
		return Event{}, fmt.Errorf("%w: hashes are %d and %d bytes, want %d",
			ErrMalformed, len(pb.GetPrevHash()), len(pb.GetHash()), len(own))
	}
	copy(prev[:], pb.GetPrevHash())
	copy(own[:], pb.GetHash())
	var at time.Time
	if pb.GetTime() != nil {
		at = pb.GetTime().AsTime()
	}
	return Event{
		ID:              pb.GetId(),
		Source:          pb.GetSource(),
		Type:            pb.GetType(),
		Subject:         pb.GetSubject(),
		Time:            at,
		DataContentType: pb.GetDataContentType(),
		Data:            pb.GetData(),
		Customer:        CustomerID(pb.GetCustomer()),
		Actor:           pb.GetActor(),
		Seq:             pb.GetSeq(),
		PrevHash:        prev,
		Hash:            own,
		SchemaVersion:   pb.GetSchemaVersion(),
	}, nil
}
