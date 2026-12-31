package node

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/spiffe/go-spiffe/v2/spiffeid"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
	"github.com/marcelomatao/dispatchyard/internal/identity/machine"
	"github.com/marcelomatao/dispatchyard/internal/resource"
)

var td = spiffeid.RequireTrustDomainFromString("dy.example.test")

// recorder keeps the reports it is given.
type recorder struct {
	mu   sync.Mutex
	got  []resource.Machine
	by   []string
	of   []eventlog.CustomerID
	fail error
}

func (r *recorder) ReportMachine(_ context.Context, c eventlog.CustomerID, actor string, m resource.Machine) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.fail != nil {
		return r.fail
	}
	r.got, r.by, r.of = append(r.got, m), append(r.by, actor), append(r.of, c)
	return nil
}

func newCA(t *testing.T, td spiffeid.TrustDomain) *machine.CA {
	t.Helper()
	cert, key, err := machine.GenerateCA(td, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	ca, err := machine.NewCA(td, cert, key)
	if err != nil {
		t.Fatal(err)
	}
	return ca
}

// certFor is a client certificate ca issues for c's machine name.
func certFor(t *testing.T, ca *machine.CA, c eventlog.CustomerID, name string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	der, err := x509.CreateCertificateRequest(rand.Reader, &x509.CertificateRequest{}, key)
	if err != nil {
		t.Fatal(err)
	}
	csr, err := x509.ParseCertificateRequest(der)
	if err != nil {
		t.Fatal(err)
	}
	id, err := machine.ID(ca.TrustDomain(), c, name)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := ca.Issue(csr, id, time.Now(), time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{cert}, PrivateKey: key}
}

// brokerFor serves h over TLS, asking for client certificates, and
// returns its address and a client with cert, or none.
func brokerFor(t *testing.T, h http.Handler) (string, func(cert *tls.Certificate) *http.Client) {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{MinVersion: tls.VersionTLS13, ClientAuth: tls.RequestClientCert}
	srv.StartTLS()
	t.Cleanup(srv.Close)
	roots := x509.NewCertPool()
	roots.AddCert(srv.Certificate())
	return srv.URL, func(cert *tls.Certificate) *http.Client {
		cfg := &tls.Config{MinVersion: tls.VersionTLS13, RootCAs: roots}
		if cert != nil {
			cfg.Certificates = []tls.Certificate{*cert}
		}
		return &http.Client{Transport: &http.Transport{TLSClientConfig: cfg}}
	}
}

const goodReport = `{"memory":{"total":8000,"free":3000},"disk":{"total":100,"free":50},` +
	`"cpu_millis":{"total":4000,"free":1000},"gpus":[]}`

// A report is recorded as the room of the machine its certificate names,
// by that machine, in its customer's log; no certificate, another CA's,
// a body that names a machine and a report that cannot be true are not.
func TestReportHandler(t *testing.T) {
	ca := newCA(t, td)
	rec := &recorder{}
	url, client := brokerFor(t, ReportHandler(ca, nil, rec))
	post := func(c *http.Client, body string) int {
		resp, err := c.Post(url+ReportPath, "application/json", strings.NewReader(body)) //nolint:noctx // a test
		if err != nil {
			t.Fatal(err)
		}
		_ = resp.Body.Close()
		return resp.StatusCode
	}
	mine := certFor(t, ca, "acme", "builder-1")
	if got := post(client(&mine), goodReport); got != http.StatusNoContent {
		t.Fatalf("POST = %d", got)
	}
	if len(rec.got) != 1 || rec.got[0].Name != "builder-1" || rec.by[0] != "machine:builder-1" || rec.of[0] != "acme" ||
		rec.got[0].Memory.Free != 3000 {
		t.Errorf("recorded %+v by %v in %v", rec.got, rec.by, rec.of)
	}
	forged := certFor(t, newCA(t, td), "acme", "builder-1")
	for name, c := range map[string]struct {
		client *http.Client
		body   string
		want   int
	}{
		"no certificate":   {client(nil), goodReport, http.StatusUnauthorized},
		"another CA's":     {client(&forged), goodReport, http.StatusUnauthorized},
		"a machine's name": {client(&mine), strings.Replace(goodReport, "{", `{"machine":"other",`, 1), http.StatusBadRequest},
		"not JSON":         {client(&mine), "memory=1", http.StatusBadRequest},
		"too big":          {client(&mine), `{"gpus":[` + strings.Repeat(`{"name":"x"},`, maxReport/13) + `{}]}`, http.StatusBadRequest},
	} {
		if got := post(c.client, c.body); got != c.want {
			t.Errorf("%s: %d, want %d", name, got, c.want)
		}
	}
	// The most steps a report may hold fit in it.
	var steps []resource.StepUse
	for i := range resource.MaxSteps {
		steps = append(steps, resource.StepUse{LeaseID: fmt.Sprintf("lse_%026d", i), MemoryBytes: 1 << 40})
	}
	full, err := json.Marshal(Report{Memory: resource.Amount{Total: 8}, Steps: steps})
	if err != nil {
		t.Fatal(err)
	}
	if got := post(client(&mine), string(full)); got != http.StatusNoContent || len(rec.got) != 2 ||
		len(rec.got[1].Steps) != resource.MaxSteps {
		t.Fatalf("a report of %d steps, %d bytes: %d", len(steps), len(full), got)
	}
	rec.fail = resource.ErrInvalid
	if got := post(client(&mine), goodReport); got != http.StatusBadRequest {
		t.Errorf("a report that cannot be true: %d, want 400", got)
	}
	if len(rec.got) != 2 {
		t.Errorf("refused reports were recorded: %+v", rec.got)
	}
}
