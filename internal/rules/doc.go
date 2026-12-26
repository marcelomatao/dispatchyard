// Package rules keeps the rules that answer routine blockers: the format of
// a rule file, and each customer's rules as events in its log. It knows no
// transport.
//
// A rule covers one kind of blocker in one repository, and only a blocker
// that offers exactly the options the rule lists. It answers with one of
// them, always the same.
//
// An admin or an operator puts a rule in, from a file or by hand, and it
// answers nothing until a person who may answer such a blocker themselves
// confirms it. An admin cannot answer blockers, so an admin cannot confirm
// one either. A changed rule is a new version, which waits in turn while the
// version before it still answers.
//
// What a rule says comes from what agents and people wrote about a
// customer's work, so it is sealed with the customer's key, as a blocker's
// text is. The log's clear fields say only which rule changed, how and by
// whom.
package rules
