package verify

// Answer is a signed answer as the wait_for_answer tool's output sends it.
// Its Signature is a "dya1." token holding the Ed25519 signature and the
// signed fields the output has no place for; see SPEC.md.
type Answer struct {
	Option     string `json:"option,omitempty"`
	Text       string `json:"text,omitempty"`
	Level      string `json:"level"`
	AnsweredBy string `json:"answered_by"`
	AnsweredAt string `json:"answered_at"`
	ExpiresAt  string `json:"expires_at"`
	Signature  string `json:"signature"`
}
