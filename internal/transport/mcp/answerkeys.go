package mcptransport

import (
	"net/http"

	"github.com/marcelomatao/dispatchyard/internal/blocker/answer"
)

// AnswerKeysPath is where the broker serves its answer key set, the public
// keys agents check its signed answers with (see
// internal/blocker/answer/SPEC.md): over HTTPS at the MCP resource's host,
// and on the local MCP socket.
const AnswerKeysPath = "/.well-known/dispatchyard-answer-keys"

// answerKeysHandler returns the handler that serves the key set of keys,
// or nil when there are none to publish.
func answerKeysHandler(keys []answer.PublicKey) (http.Handler, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	doc, err := answer.MarshalKeySet(keys...)
	if err != nil {
		return nil, err
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			w.Header().Set("Allow", "GET, HEAD")
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		h := w.Header()
		h.Set("Content-Type", "application/json")
		h.Set("X-Content-Type-Options", "nosniff")
		// Keys change rarely, and a client that meets an unknown key id
		// fetches again.
		h.Set("Cache-Control", "max-age=300")
		// The client has gone if this fails; there is no one to tell.
		_, _ = w.Write(doc)
	}), nil
}
