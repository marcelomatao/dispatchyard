package join

import (
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"net/http"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
)

// The paths of the machines' routes.
const (
	JoinPath     = "/machines/v1/join"
	JoinNodePath = "/machines/v1/join-node"
	RenewPath    = "/machines/v1/renew"
)

// maxBody bounds a request: a code and a certificate request are small.
const maxBody = 16 << 10

// Request is the body of a join: the code, and a PEM certificate
// request for the node agent's own key. Its subject and names are ignored:
// the certificate names the code's machine.
type Request struct {
	Code string `json:"code"`
	CSR  string `json:"csr"`
}

// NodeRequest is the body of a Kubernetes node's join: its agent's service
// account token, and a PEM certificate request for its own key.
type NodeRequest struct {
	Token string `json:"token"`
	CSR   string `json:"csr"`
}

// RenewRequest is the body of a renewal: a PEM certificate request for
// the node agent's next key.
type RenewRequest struct {
	CSR string `json:"csr"`
}

// Certificate is the answer to a join or a renewal: the machine's PEM
// certificate, its SPIFFE ID, when it expires, and the PEM certificate of
// the CA that issued it, which the node agent keeps to check the broker's
// machines' certificates.
type Certificate struct {
	Certificate string    `json:"certificate"`
	SPIFFEID    string    `json:"spiffe_id"`
	NotAfter    time.Time `json:"not_after"`
	CA          string    `json:"ca"`
}

// Handler serves the machines' routes: a join, which needs no client
// certificate, the code or the node's token being the machine's
// credential, and a renewal,
// which needs the machine's latest certificate over mutual TLS. Serve it
// on a listener that asks for, but does not itself check, client
// certificates (tls.RequestClientCert): Renew checks them.
func (s *Service) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST "+JoinPath, func(w http.ResponseWriter, r *http.Request) {
		var in Request
		csr, ok := s.read(w, r, &in, func() string { return in.CSR })
		if !ok {
			return
		}
		der, id, err := s.Join(r.Context(), in.Code, csr)
		s.answer(w, der, id, err)
	})
	mux.HandleFunc("POST "+JoinNodePath, func(w http.ResponseWriter, r *http.Request) {
		var in NodeRequest
		csr, ok := s.read(w, r, &in, func() string { return in.CSR })
		if !ok {
			return
		}
		der, id, err := s.JoinNode(r.Context(), in.Token, csr)
		if err != nil && s.opts.Log != nil {
			// Why is for the broker's log only: the token's holder may be anyone.
			s.opts.Log.WarnContext(r.Context(), "a Kubernetes node's join was refused", "err", err)
		}
		s.answer(w, der, id, err)
	})
	mux.HandleFunc("POST "+RenewPath, func(w http.ResponseWriter, r *http.Request) {
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			fail(w, http.StatusUnauthorized, "a renewal needs the machine's certificate over mutual TLS")
			return
		}
		var in RenewRequest
		csr, ok := s.read(w, r, &in, func() string { return in.CSR })
		if !ok {
			return
		}
		der, id, err := s.Renew(r.Context(), r.TLS.PeerCertificates, csr)
		s.answer(w, der, id, err)
	})
	return mux
}

// read decodes r's JSON body into in and the PEM request csrOf gives,
// answering a bad one itself.
func (s *Service) read(w http.ResponseWriter, r *http.Request, in any, csrOf func() string) (*x509.CertificateRequest, bool) {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	dec.DisallowUnknownFields()
	if err := dec.Decode(in); err != nil {
		fail(w, http.StatusBadRequest, "the body is not a request")
		return nil, false
	}
	b, _ := pem.Decode([]byte(csrOf()))
	if b == nil || b.Type != "CERTIFICATE REQUEST" {
		fail(w, http.StatusBadRequest, "csr is not a PEM certificate request")
		return nil, false
	}
	csr, err := x509.ParseCertificateRequest(b.Bytes)
	if err != nil {
		fail(w, http.StatusBadRequest, "csr is not a PEM certificate request")
		return nil, false
	}
	return csr, true
}

func (s *Service) answer(w http.ResponseWriter, der []byte, id spiffeid.ID, err error) {
	switch {
	case errors.Is(err, ErrBadCode):
		fail(w, http.StatusForbidden, "the join code is unknown, used or expired")
		return
	case errors.Is(err, ErrBadToken):
		fail(w, http.StatusForbidden, "the token is not one of a listed cluster's node agent")
		return
	case errors.Is(err, ErrNameTaken):
		fail(w, http.StatusConflict, "a machine of this node's name joined with a code or from another cluster")
		return
	case errors.Is(err, ErrNotJoined):
		fail(w, http.StatusForbidden, "the certificate is not the machine's latest")
		return
	case errors.Is(err, machine.ErrInvalid):
		// A certificate that does not check, or a request for a key the CA
		// does not issue for: the message says which, and nothing secret.
		fail(w, http.StatusBadRequest, err.Error())
		return
	case err != nil:
		fail(w, http.StatusInternalServerError, "the certificate was not issued")
		return
	}
	cert, perr := x509.ParseCertificate(der)
	if perr != nil {
		fail(w, http.StatusInternalServerError, "the certificate was not issued")
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	_ = json.NewEncoder(w).Encode(Certificate{
		Certificate: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})),
		SPIFFEID:    id.String(), NotAfter: cert.NotAfter.UTC(), CA: string(s.opts.CA.CertPEM()),
	})
}

func fail(w http.ResponseWriter, status int, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"error": msg})
}
