package agent

import (
	"encoding/json"
	"strings"

	"github.com/go-jose/go-jose/v4/jwt"
)

// tokenClaims are the claims the broker reads from an access token.
type tokenClaims struct {
	jwt.Claims
	ClientID string          `json:"client_id"`
	AZP      string          `json:"azp"`
	Scope    string          `json:"scope"`
	SCP      json.RawMessage `json:"scp"`
}

// clientOf returns the OAuth client a token was issued to: its client_id
// claim (RFC 9068), else its azp claim (OpenID Connect, as many providers
// send), else its sub claim, which RFC 9068 makes the client id when a
// client acts on its own behalf. A token whose client_id and azp differ is
// refused, since which client it names is not clear.
func clientOf(c tokenClaims) (string, error) {
	switch {
	case c.ClientID != "" && c.AZP != "" && c.ClientID != c.AZP:
		return "", errNoClient
	case c.ClientID != "":
		return c.ClientID, nil
	case c.AZP != "":
		return c.AZP, nil
	case c.Subject != "":
		return c.Subject, nil
	}
	return "", errNoClient
}

// scopesOf returns a token's scopes: the space-separated scope claim (RFC
// 9068, RFC 8693), else the scp claim, which some providers send as a
// space-separated string and others as a list.
func scopesOf(c tokenClaims) ([]string, error) {
	if c.Scope != "" {
		return strings.Fields(c.Scope), nil
	}
	if len(c.SCP) == 0 || string(c.SCP) == "null" {
		return nil, nil
	}
	var s string
	if err := json.Unmarshal(c.SCP, &s); err == nil {
		return strings.Fields(s), nil
	}
	var list []string
	if err := json.Unmarshal(c.SCP, &list); err != nil {
		return nil, err
	}
	return list, nil
}
