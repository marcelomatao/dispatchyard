// Package answer makes and checks the broker's signed answers to blockers.
//
// An answer records the blocker it answers, a fingerprint of that blocker's
// content, the level, the option chosen or the answer in words, who answered
// and how they signed in, when, and until when it holds. The broker signs it
// with Ed25519. An agent checks the signature against the blocker as it
// knows it before it acts, so an answer to one version of one blocker is
// useless for any other: a changed question, option or piece of evidence
// changes the fingerprint, and another blocker has another id.
//
// SPEC.md in this folder defines the byte encodings exactly, for the clients
// in other languages, and testdata/vectors.json holds answers they must
// accept and refuse. The package knows no transport.
package answer
