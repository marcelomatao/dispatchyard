package plugins

import "strings"

// GrantFor finds what a grant gives name, such as a model account or a
// machine, for a customer's lease. A grant names each one as NAME, which
// is every customer's, or as CUSTOMER/NAME, which is that customer's alone
// and wins for it. A customer or name with a slash in it finds nothing, so
// a request cannot spell another customer's entry.
func GrantFor[T any](granted map[string]T, customer, name string) (T, bool) {
	var none T
	if name == "" || strings.Contains(customer, "/") || strings.Contains(name, "/") {
		return none, false
	}
	if customer != "" {
		if v, ok := granted[customer+"/"+name]; ok {
			return v, true
		}
	}
	v, ok := granted[name]
	return v, ok
}

// GrantName splits a name a grant gives, NAME or CUSTOMER/NAME, and
// reports whether it is one.
func GrantName(s string) (customer, name string, ok bool) {
	customer, name, qualified := strings.Cut(s, "/")
	if !qualified {
		return "", s, s != ""
	}
	return customer, name, customer != "" && name != "" && !strings.Contains(name, "/")
}
