package verify

import (
	"encoding/binary"
	"time"
)

// The encodings of SPEC.md are built from a string, its length first as 4
// bytes big-endian; a count, the same 4 bytes; and a time, its seconds since
// the Unix epoch as 8 bytes big-endian two's complement and then its
// nanoseconds within the second as 4 bytes. Every field is checked far below
// 4 GiB before it is encoded.

func putStr(b []byte, s string) []byte {
	b = binary.BigEndian.AppendUint32(b, uint32(len(s))) //nolint:gosec // fields are bounded far below 4 GiB
	return append(b, s...)
}

func putCount(b []byte, n int) []byte {
	return binary.BigEndian.AppendUint32(b, uint32(n)) //nolint:gosec // counts are bounded by the schema
}

func putTime(b []byte, t time.Time) []byte {
	b = binary.BigEndian.AppendUint64(b, uint64(t.Unix()))          //nolint:gosec // two's complement, as SPEC.md says
	return binary.BigEndian.AppendUint32(b, uint32(t.Nanosecond())) //nolint:gosec // always below 1e9
}

// getStr reads one length-prefixed string from the front of b.
func getStr(b []byte) (s string, rest []byte, ok bool) {
	if len(b) < 4 {
		return "", nil, false
	}
	n := uint64(binary.BigEndian.Uint32(b))
	b = b[4:]
	if n > uint64(len(b)) {
		return "", nil, false
	}
	return string(b[:n]), b[n:], true
}
