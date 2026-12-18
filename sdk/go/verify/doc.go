// Package verify checks a Dispatchyard broker's signed answer to a blocker
// before an agent acts on it, as internal/blocker/answer/SPEC.md says: the
// Ed25519 signature by a key the agent trusts, the binding to the blocker the
// agent raised and to the content it raised, the answer's expiry, and the
// level limits of who may answer.
//
// It is a second implementation of that specification, written from it and
// sharing no code with the broker, so a bug in one is caught by the shared
// client fixtures (testdata/clients) rather than copied into the other.
package verify
