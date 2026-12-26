package role

// scope is what a person holds for one customer beyond what they hold for
// every customer.
type scope struct {
	roles    []Role
	maxLevel Level
}

// scopes are a person's, by the customer's id. Identity keeps a pointer to
// them, so it stays comparable.
type scopes map[string]scope

// For returns the identity narrowed to customer: with what the person holds
// for every customer and what they hold for this one, and nothing for any
// other. Whoever acts for customer asks Allows and MayAnswer of it, never of
// the identity as it signed in, which holds only what counts for all. An
// identity that was narrowed to another customer holds nothing for this one.
func (id Identity) For(customer string) Identity {
	switch {
	case customer == "" || id.within == customer:
		return id
	case id.within != "":
		return Identity{Name: id.Name, within: customer, signIn: id.signIn}
	}
	out := id
	if id.scoped != nil {
		if s, ok := (*id.scoped)[customer]; ok {
			out = NewIdentity(id.Name, max(id.maxLevel, s.maxLevel), append(id.Roles(), s.roles...)...)
			out.signIn = id.signIn
		}
	}
	out.scoped, out.within = nil, customer
	return out
}

// Within is the customer that For narrowed the identity to, "" for none.
func (id Identity) Within() string { return id.within }

// AllowsSome reports whether id may do what p covers for every customer or
// for some.
func AllowsSome(id Identity, p Permission) bool {
	if Allows(id, p) {
		return true
	}
	if id.scoped == nil {
		return false
	}
	for c := range *id.scoped {
		if Allows(id.For(c), p) {
			return true
		}
	}
	return false
}
