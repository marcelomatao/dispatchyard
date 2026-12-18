package httptransport

import "strings"

// lineEnds are the ends of a line in a server-sent stream.
var lineEnds = strings.NewReplacer("\r\n", "\n", "\r", "\n")

// sseMessage returns a server-sent message of id and data, each line of
// data its own field. A client ends a line at CR, LF or CRLF, so each of
// them ends one here, and no text in data can start a field of its own:
// a client joins the lines with LF, as an HTML parser reads a CR.
func sseMessage(id, data string) string {
	var b strings.Builder
	b.WriteString("id: " + id + "\n")
	for line := range strings.SplitSeq(lineEnds.Replace(data), "\n") {
		b.WriteString("data: " + line + "\n")
	}
	b.WriteString("\n")
	return b.String()
}
