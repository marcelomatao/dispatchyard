package httptransport

import (
	"bufio"
	"context"
	"io"
	"strings"
	"testing"
)

// sse is one message a browser's EventSource reads: its fields, as the
// HTML standard's parser reads them.
type sse struct {
	id, event, data, retry string
	hasID, hasRetry        bool
	comment                bool
}

// readSSE reads server-sent messages from r into out as the HTML
// standard says a browser does: a line ends at CR, LF or CRLF, a field's
// value loses one leading space, data lines join with LF, and a blank
// line ends a message.
func readSSE(ctx context.Context, r io.Reader, out chan<- sse) {
	br := bufio.NewReader(r)
	var m sse
	var data []string
	for {
		line, err := readLine(br)
		if err != nil {
			return
		}
		if line == "" {
			m.data = strings.Join(data, "\n")
			select {
			case out <- m:
			case <-ctx.Done():
				return
			}
			m, data = sse{}, nil
			continue
		}
		field, value, _ := strings.Cut(line, ":")
		value = strings.TrimPrefix(value, " ")
		switch field {
		case "":
			m.comment = true
		case "id":
			m.id, m.hasID = value, true
		case "event":
			m.event = value
		case "data":
			data = append(data, value)
		case "retry":
			m.retry, m.hasRetry = value, true
		}
	}
}

// readLine reads a line ended by CR, LF or CRLF, without its end.
func readLine(br *bufio.Reader) (string, error) {
	var b strings.Builder
	for {
		c, err := br.ReadByte()
		if err != nil {
			return "", err
		}
		switch c {
		case '\n':
			return b.String(), nil
		case '\r':
			if next, err := br.Peek(1); err == nil && next[0] == '\n' {
				_, _ = br.ReadByte()
			}
			return b.String(), nil
		}
		b.WriteByte(c)
	}
}

// Each line of a message's data is a data field, whichever of CR, LF and
// CRLF ends it, so a browser reads the data whole, with LF for each end,
// and no line of it as a field of its own.
func TestSSEMessageEndsEveryLine(t *testing.T) {
	data := "<p>a\rid: x\r\nretry: 1\nevent: evil\r\r</p>"
	msg := sseMessage("local:7", data)
	out := make(chan sse, 1)
	readSSE(t.Context(), strings.NewReader(msg), out)
	m := <-out
	want := sse{id: "local:7", hasID: true, data: "<p>a\nid: x\nretry: 1\nevent: evil\n\n</p>"}
	if m != want {
		t.Errorf("a browser reads %q as %+v, want %+v", msg, m, want)
	}
	if !strings.HasSuffix(msg, "\n\n") || strings.Count(msg, "\n\n") != 1 {
		t.Errorf("message %q does not end once, at its end", msg)
	}
}
