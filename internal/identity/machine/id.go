// Package machine is how machines prove who they are to the broker: each
// node agent holds a short-lived certificate, issued by the broker's
// machine CA, that names it with a SPIFFE ID,
// spiffe://<trust domain>/customer/<customer>/machine/<name>, and uses it
// for mutual TLS. The package issues and checks those certificates; it
// knows no transport.
package machine

import (
	"errors"
	"fmt"
	"strings"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// ErrInvalid is returned for a name, ID, request or certificate that is
// not what a machine's should be.
var ErrInvalid = errors.New("machine: invalid")

// maxName is the longest machine name, as package resource allows.
const maxName = 63

// CheckName checks a machine's name: 1 to 63 letters, digits, '.', '_' or
// '-', and not "." or "..", so that it is one segment of a SPIFFE ID.
func CheckName(name string) error {
	if name == "" || len(name) > maxName || name == "." || name == ".." {
		return fmt.Errorf("%w: a machine name of %d bytes, want 1 to %d", ErrInvalid, len(name), maxName)
	}
	for _, c := range name {
		if !nameChar(c) {
			return fmt.Errorf("%w: a machine name may hold letters, digits, '.', '_' and '-' only", ErrInvalid)
		}
	}
	return nil
}

func nameChar(c rune) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '.' || c == '_' || c == '-'
}

// ID returns the SPIFFE ID of customer's machine called name in td.
func ID(td spiffeid.TrustDomain, customer eventlog.CustomerID, name string) (spiffeid.ID, error) {
	if err := CheckName(name); err != nil {
		return spiffeid.ID{}, err
	}
	id, err := spiffeid.FromSegments(td, "customer", string(customer), "machine", name)
	if err != nil {
		return spiffeid.ID{}, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	return id, nil
}

// Parse returns the customer and the name of the machine id names, which
// must be a machine's ID in td.
func Parse(td spiffeid.TrustDomain, id spiffeid.ID) (eventlog.CustomerID, string, error) {
	if !id.MemberOf(td) {
		return "", "", fmt.Errorf("%w: %s is not in the trust domain %s", ErrInvalid, id, td)
	}
	seg := strings.Split(strings.TrimPrefix(id.Path(), "/"), "/")
	if len(seg) != 4 || seg[0] != "customer" || seg[1] == "" || seg[2] != "machine" || CheckName(seg[3]) != nil {
		return "", "", fmt.Errorf("%w: %s is not a machine's ID", ErrInvalid, id)
	}
	return eventlog.CustomerID(seg[1]), seg[3], nil
}
