package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"text/tabwriter"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protojson"
	"google.golang.org/protobuf/proto"
)

// table writes rows of cleaned text in aligned columns.
type table struct {
	tw *tabwriter.Writer
}

// newTable starts a table on w with a header row.
func newTable(w io.Writer, header ...string) *table {
	t := &table{tw: tabwriter.NewWriter(w, 0, 8, 2, ' ', 0)}
	t.row(header...)
	return t
}

// row adds a row; each cell is cleaned with cleanLine.
func (t *table) row(cells ...string) {
	for i, c := range cells {
		cells[i] = cleanLine(c)
	}
	_, _ = io.WriteString(t.tw, strings.Join(cells, "\t")+"\n") // the error comes back at flush
}

// flush writes the table out.
func (t *table) flush() error { return t.tw.Flush() }

// writeJSON writes m as the admin API's JSON, indented, with every C1
// control and bidi override escaped too, so the output is safe to print
// to a terminal as well as to parse.
func writeJSON(w io.Writer, m proto.Message) error {
	raw, err := protojson.Marshal(m)
	if err != nil {
		return fmt.Errorf("encode JSON: %w", err)
	}
	var b bytes.Buffer
	if err := json.Indent(&b, raw, "", "  "); err != nil {
		return fmt.Errorf("encode JSON: %w", err)
	}
	out := make([]byte, 0, b.Len()+1)
	for s := b.Bytes(); len(s) > 0; {
		r, size := utf8.DecodeRune(s)
		if r != '\n' && dropped(r) {
			// Only a string can hold such a rune in valid JSON.
			out = fmt.Appendf(out, `\u%04x`, r)
		} else {
			out = append(out, s[:size]...)
		}
		s = s[size:]
	}
	out = append(out, '\n')
	_, err = w.Write(out)
	return err
}
