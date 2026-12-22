package httptransport

import (
	"errors"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// Bounds of an event stream's cursor.
const (
	// maxStreamCustomers is how many customers one stream may follow.
	maxStreamCustomers = 32
	// maxCursorBytes bounds a cursor as a client sends it back.
	maxCursorBytes = 8 << 10
)

// cursor is where an event stream is in each customer's log it follows:
// the position of the last event it sent of that customer, or the one it
// started after. Its string is the stream's event id, which a client sends
// back as Last-Event-ID or after= to resume: each customer and position
// as "customer:position", the customer's bytes other than letters, digits
// and -._~ escaped as %XX, joined by commas in the customers' order, such
// as "acme:12,globex:7".
type cursor map[eventlog.CustomerID]uint64

var errCursor = errors.New("the cursor is not one this stream sent")

// String returns the cursor as the stream sends it.
func (c cursor) String() string {
	var b strings.Builder
	for i, customer := range slices.Sorted(maps.Keys(c)) {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(escapeCustomer(string(customer)))
		b.WriteByte(':')
		b.WriteString(strconv.FormatUint(c[customer], 10))
	}
	return b.String()
}

// parseCursor reads a cursor in the form String writes, and refuses any
// other: each customer once, escaped as String escapes it, with a whole
// position in decimal with no leading zero, at most maxStreamCustomers of
// them.
func parseCursor(s string) (cursor, error) {
	if s == "" || len(s) > maxCursorBytes {
		return nil, errCursor
	}
	entries := strings.Split(s, ",")
	if len(entries) > maxStreamCustomers {
		return nil, fmt.Errorf("%w: it names over %d customers", errCursor, maxStreamCustomers)
	}
	c := make(cursor, len(entries))
	for _, entry := range entries {
		raw, num, ok := strings.Cut(entry, ":")
		if !ok || raw == "" || num == "" || num[0] == '+' || num[0] == '0' && num != "0" {
			return nil, errCursor
		}
		name, err := url.PathUnescape(raw)
		if err != nil || escapeCustomer(name) != raw {
			return nil, errCursor
		}
		pos, err := strconv.ParseUint(num, 10, 64)
		if err != nil {
			return nil, errCursor
		}
		customer := eventlog.CustomerID(name)
		if _, dup := c[customer]; dup {
			return nil, fmt.Errorf("%w: it names a customer twice", errCursor)
		}
		c[customer] = pos
	}
	return c, nil
}

// escapeCustomer returns s with every byte but letters, digits and -._~
// as %XX, in upper case.
func escapeCustomer(s string) string {
	const hex = "0123456789ABCDEF"
	var b strings.Builder
	for i := range len(s) {
		switch ch := s[i]; {
		case 'a' <= ch && ch <= 'z', 'A' <= ch && ch <= 'Z', '0' <= ch && ch <= '9',
			ch == '-', ch == '.', ch == '_', ch == '~':
			b.WriteByte(ch)
		default:
			b.WriteByte('%')
			b.WriteByte(hex[ch>>4])
			b.WriteByte(hex[ch&0xf])
		}
	}
	return b.String()
}
