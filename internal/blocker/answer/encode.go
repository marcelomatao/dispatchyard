package answer

import (
	"encoding/binary"
	"time"
)

// The encodings in SPEC.md are built from three pieces: a string or byte
// string, its length as a 4-byte big-endian unsigned integer first; a count,
// the same 4 bytes; and a time, as the signed 8-byte big-endian seconds since
// the Unix epoch and then the 4-byte big-endian nanoseconds within the second.

func appendStr(b []byte, s string) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(s))) //nolint:gosec // every field is checked far below 4 GiB
	return append(b, s...)
}

func appendCount(b []byte, n int) []byte {
	return binary.BigEndian.AppendUint32(b, uint32(n)) //nolint:gosec // counts are bounded by the blocker's limits
}

func appendTime(b []byte, t time.Time) []byte {
	b = binary.BigEndian.AppendUint64(b, uint64(t.Unix()))          //nolint:gosec // two's complement, as SPEC.md says
	return binary.BigEndian.AppendUint32(b, uint32(t.Nanosecond())) //nolint:gosec // always below 1e9
}
