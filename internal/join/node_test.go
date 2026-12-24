package join

import (
	"bytes"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/identity/kubenode"
	"github.com/marcelomatao/dispatchyard/internal/identity/kubenode/kubenodetest"
	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
)

func nodeService(t *testing.T, log *slog.Logger, clusters ...*kubenodetest.Cluster) (*Service, *clock) {
	t.Helper()
	clk := &clock{now: t0}
	list := make([]kubenode.Cluster, 0, len(clusters))
	for _, c := range clusters {
		list = append(list, c.Cluster)
	}
	nodes, err := kubenode.New(list, clk.Now)
	if err != nil {
		t.Fatal(err)
	}
	s, err := NewService(memory.New(), Options{CA: newCA(t, td), Clock: clk.Now, Nodes: nodes, Log: log})
	if err != nil {
		t.Fatal(err)
	}
	return s, clk
}

// A node joins its cluster's customer under its own name with its pod's
// token, and again when its certificate is gone; the earlier certificate
// then renews no more.
func TestJoinNode(t *testing.T) {
	east := kubenodetest.New(t, "east", "acme")
	s, clk := nodeService(t, nil, east)
	first, id, err := s.JoinNode(t.Context(), east.Token(t, "node-1", t0), csr(t))
	if err != nil {
		t.Fatal(err)
	}
	if id.String() != "spiffe://dy.example.test/customer/acme/machine/node-1" || parse(t, first).URIs[0].String() != id.String() {
		t.Errorf("joined as %s", id)
	}
	clk.now = clk.now.Add(time.Minute)
	again, _, err := s.JoinNode(t.Context(), east.Token(t, "node-1", clk.now), csr(t))
	if err != nil {
		t.Fatalf("the node joining again: %v", err)
	}
	if _, _, err := s.Renew(t.Context(), []*x509.Certificate{parse(t, first)}, csr(t)); !errors.Is(err, ErrNotJoined) {
		t.Errorf("renewing the earlier certificate: %v, want ErrNotJoined", err)
	}
	if _, _, err := s.Renew(t.Context(), []*x509.Certificate{parse(t, again)}, csr(t)); err != nil {
		t.Errorf("renewing the latest certificate: %v", err)
	}
	var m Machine
	if err := s.Read(t.Context(), "acme", func(v *View) { m, _ = v.Machine("node-1") }); err != nil || m.Cluster != "east" {
		t.Errorf("the machine as kept: %+v, %v", m, err)
	}
}

// A cluster's word about its nodes' names cannot take over a machine that
// joined with a code, nor another cluster's node.
func TestJoinNodeTakesNoOtherMachine(t *testing.T) {
	east, west := kubenodetest.New(t, "east", "acme"), kubenodetest.New(t, "west", "acme")
	s, _ := nodeService(t, nil, east, west)
	code, _, err := s.MakeCode(t.Context(), "acme", "user:ana", "builder-1")
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Join(t.Context(), code, csr(t)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.JoinNode(t.Context(), east.Token(t, "builder-1", t0), csr(t)); !errors.Is(err, ErrNameTaken) {
		t.Errorf("as a machine that joined with a code: %v, want ErrNameTaken", err)
	}
	if _, _, err := s.JoinNode(t.Context(), east.Token(t, "node-1", t0), csr(t)); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.JoinNode(t.Context(), west.Token(t, "node-1", t0), csr(t)); !errors.Is(err, ErrNameTaken) {
		t.Errorf("as another cluster's node: %v, want ErrNameTaken", err)
	}
	long := strings.Repeat("n", 64)
	if _, _, err := s.JoinNode(t.Context(), east.Token(t, long, t0), csr(t)); !errors.Is(err, machine.ErrInvalid) {
		t.Errorf("a name too long for a machine: %v, want machine.ErrInvalid", err)
	}
	none, _ := newService(t)
	if _, _, err := none.JoinNode(t.Context(), east.Token(t, "node-1", t0), csr(t)); !errors.Is(err, ErrBadToken) {
		t.Errorf("with no cluster listed: %v, want ErrBadToken", err)
	}
}

// Over HTTP a refusal's reason goes to the broker's log, not to whoever
// sent the token, and the token to neither.
func TestJoinNodeRoute(t *testing.T) {
	east, stranger := kubenodetest.New(t, "east", "acme"), kubenodetest.New(t, "east", "acme")
	var log bytes.Buffer
	s, _ := nodeService(t, slog.New(slog.NewTextHandler(&log, nil)), east)
	post := func(token string) *httptest.ResponseRecorder {
		b, err := json.Marshal(NodeRequest{Token: token, CSR: string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE REQUEST", Bytes: csr(t).Raw}))})
		if err != nil {
			t.Fatal(err)
		}
		rec := httptest.NewRecorder()
		s.Handler().ServeHTTP(rec, httptest.NewRequestWithContext(t.Context(), http.MethodPost, JoinNodePath, bytes.NewReader(b)))
		return rec
	}
	if rec := post(east.Token(t, "node-1", t0)); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), "/machine/node-1") {
		t.Errorf("a node: %d %s", rec.Code, rec.Body)
	}
	bad := stranger.Token(t, "node-1", t0)
	rec := post(bad)
	if rec.Code != http.StatusForbidden || strings.Contains(rec.Body.String(), "signature") {
		t.Errorf("a stranger's token: %d %s", rec.Code, rec.Body)
	}
	if !strings.Contains(log.String(), "signature") || strings.Contains(log.String(), strings.Split(bad, ".")[2]) {
		t.Errorf("the log: %s", log.String())
	}
}
