package answer

import (
	"errors"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/blocker"
	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/role"
)

// Limits of an answer. The option and text lengths are those of version 1 of
// the wait_for_answer and answer tools' schemas; lengths in characters count
// Unicode code points, as JSON Schema does.
const (
	MaxOptionLen   = blocker.MaxOptionLen // characters
	MaxTextLen     = 4000                 // characters
	MaxNameLen     = 256                  // characters, the schema's answered_by
	MaxNameSize    = 1000                 // bytes, so the event's actor fits the log
	MaxIssuerSize  = 512                  // bytes
	MaxSubjectSize = 255                  // bytes, OpenID Connect's limit on sub
)

// Times of an answer.
const (
	// DefaultTTL is how long an answer holds when the request names no time.
	DefaultTTL = 24 * time.Hour
	// MaxTTL is the longest an answer may hold.
	MaxTTL = 7 * 24 * time.Hour
	// MaxClockSkew is how far ahead of the checker's clock an answer's or a
	// sign-in's time may be.
	MaxClockSkew = time.Minute
)

// ErrNotAllowed is returned when the answerer may not answer the blocker's
// level.
var ErrNotAllowed = errors.New("answer: the answerer may not answer this level")

// Kind is what answered: a person, a manager agent, a rule or the judgment
// agent.
type Kind uint8

// The kinds of answerer.
const (
	Person       Kind = iota + 1 // a person, signed in with OIDC or on the local socket
	ManagerAgent                 // a manager agent, within a level an admin delegated to it
	Rule                         // a rule that a person confirmed
	Judgment                     // the broker's judgment agent, a model
)

var kindNames = [...]string{Person: "person", ManagerAgent: "agent", Rule: "rule", Judgment: "judgment"}

// String returns the kind's name as SPEC.md encodes it, or "" for no kind.
func (k Kind) String() string {
	if k < Person || k > Judgment {
		return ""
	}
	return kindNames[k]
}

// Method is how an answerer signed in.
type Method uint8

// The sign-in methods.
const (
	OIDC            Method = iota + 1 // OpenID Connect; At is the provider's auth_time
	LocalSocket                       // the owner of a local broker's socket; At is when the connection was checked
	AgentToken                        // an agent's OAuth access token; At is when the token was issued
	ConfirmedRule                     // no sign-in: a person confirmed the rule; At is when
	CheckedProposal                   // no sign-in: the broker checked the judgment agent's proposal; At is when it came
)

var methodNames = [...]string{OIDC: "oidc", LocalSocket: "local-socket", AgentToken: "agent-token",
	ConfirmedRule: "confirmed-rule", CheckedProposal: "checked-proposal"}

// String returns the method's name as SPEC.md encodes it, or "" for none.
func (m Method) String() string {
	if m < OIDC || m > CheckedProposal {
		return ""
	}
	return methodNames[m]
}

// BrokerIssuer is the Issuer of a rule and of the judgment agent.
const BrokerIssuer = "dispatchyard"

// Answerer is who answered. Issuer and Subject identify them: an OpenID
// Connect issuer and subject, "local" and the user id for the local socket's
// owner, an agent token's issuer and client id, or, for what the broker
// itself answers with, BrokerIssuer and the rule's id and version or the
// model. Name is how they are shown,
// the answered_by of the wait_for_answer tool. MaxLevel is the highest level
// they may answer when they answer.
type Answerer struct {
	Kind     Kind
	Name     string
	Issuer   string
	Subject  string
	MaxLevel blocker.Level
}

// SignIn is how and when the answerer signed in.
type SignIn struct {
	Method Method
	At     time.Time
}

// Answer is a signed answer to a blocker. Option is empty when none was
// chosen and Text when none was written; one of them is set. The times are
// in UTC, in whole seconds.
type Answer struct {
	BlockerID   string
	Customer    eventlog.CustomerID
	Fingerprint Fingerprint
	Level       blocker.Level
	Option      string
	Text        string
	By          Answerer
	SignIn      SignIn
	AnsweredAt  time.Time
	ExpiresAt   time.Time
	KeyID       string
	Signature   []byte
}

// PersonAnswerer returns the answerer for the person id, known to their
// identity provider as issuer and subject, with the highest level
// role.MayAnswer lets them answer, or none.
func PersonAnswerer(id role.Identity, issuer, subject string) Answerer {
	a := Answerer{Kind: Person, Name: id.Name, Issuer: issuer, Subject: subject}
	for l := blocker.LevelD; l >= blocker.LevelA; l-- {
		if role.MayAnswer(id, roleLevel(l)) {
			a.MaxLevel = l
			break
		}
	}
	return a
}

// mayAnswer reports whether a may answer level l: a's kind may answer l
// (KindMayAnswer), a's highest level is one its kind may hold, and
// role.MayAnswer allows it for an operator holding that highest level.
func (a Answerer) mayAnswer(l blocker.Level) bool {
	if !KindMayAnswer(a.Kind, l) || a.MaxLevel > ceiling(a.Kind) {
		return false
	}
	id := role.NewIdentity(a.Name, roleLevel(a.MaxLevel), role.Operator)
	return role.MayAnswer(id, roleLevel(l))
}

// roleLevel returns l as package role numbers it; both number A to D from 1.
func roleLevel(l blocker.Level) role.Level { return role.Level(l) }
