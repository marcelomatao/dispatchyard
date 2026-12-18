package dispatchyard

import "github.com/modelcontextprotocol/go-sdk/mcp"

// Endpoint is where a broker is and how to reach it. Each connection, the
// first and every reconnect, is made afresh from it.
type Endpoint struct {
	name      string
	transport func() (mcp.Transport, error)
}

// TransportEndpoint is a broker reached over the MCP transports newTransport
// makes, one per connection: for another transport, or a test's.
func TransportEndpoint(name string, newTransport func() (mcp.Transport, error)) Endpoint {
	return Endpoint{name: name, transport: newTransport}
}
