// Package blocker takes in the blockers agents raise: it checks every field of
// a raise_blocker input against version 1 of the tool's published schema and
// the broker's own bounds on time. It knows no transport; the MCP handler
// calls it.
package blocker
