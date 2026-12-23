package node

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"sync"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/join"
	"github.com/marcelomatao/dispatchyard/internal/resource"
)

// DefaultEvery is how often the agent reports by default.
const DefaultEvery = 15 * time.Second

// Agent is the node agent: it reports the machine's room to the brokers
// and keeps its certificate renewed. It takes no requests of its own.
type Agent struct {
	// Broker is the brokers' machines' address, https://host:port.
	Broker *url.URL
	// Roots checks the brokers' TLS certificate; nil means the system's.
	Roots *x509.CertPool
	// Dir is the folder of the machine's identity, as node join saved it.
	Dir string
	// Meter measures the machine.
	Meter interface {
		Measure(ctx context.Context) (resource.Machine, error)
	}
	// Every is how often it reports; zero means DefaultEvery.
	Every time.Duration
	// Logger receives what fails. Nil discards it.
	Logger *slog.Logger

	mu sync.Mutex
	id *join.Identity
	hc *http.Client
}

// Run reports the machine's room every a.Every and renews its certificate
// until ctx is done, and then returns nil. A failed report is logged and
// the next one goes as planned. It returns join.ErrExpired when the
// certificate expired before it could renew it.
func (a *Agent) Run(ctx context.Context) error {
	log := a.Logger
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	id, err := join.LoadIdentity(a.Dir)
	if err != nil {
		return err
	}
	a.setIdentity(id)
	// One client for every report; each connection presents the identity
	// that is current when it opens.
	a.hc = &http.Client{Timeout: 30 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{
		MinVersion: tls.VersionTLS13, RootCAs: a.Roots,
		GetClientCertificate: func(*tls.CertificateRequestInfo) (*tls.Certificate, error) {
			a.mu.Lock()
			defer a.mu.Unlock()
			cert := a.id.TLS()
			return &cert, nil
		},
	}}}
	defer a.hc.CloseIdleConnections()
	every := a.Every
	if every == 0 {
		every = DefaultEvery
	}
	ctx, stop := context.WithCancel(ctx)
	defer stop()
	renewed := make(chan error, 1)
	go func() {
		renewed <- join.KeepRenewed(ctx, &join.Client{Broker: a.Broker, Roots: a.Roots}, a.Dir, join.RenewOptions{
			Renewed: a.setIdentity, Logger: log,
		})
		stop()
	}()
	tick := time.NewTicker(every)
	defer tick.Stop()
	for {
		if err := a.report(ctx); err != nil && ctx.Err() == nil {
			log.WarnContext(ctx, "report the machine's room", "err", err)
		}
		select {
		case <-ctx.Done():
			return <-renewed
		case <-tick.C:
		}
	}
}

// setIdentity makes id the one new connections present, and closes the
// idle ones, which present the one before.
func (a *Agent) setIdentity(id *join.Identity) {
	a.mu.Lock()
	a.id = id
	hc := a.hc
	a.mu.Unlock()
	if hc != nil {
		hc.CloseIdleConnections()
	}
}

// report measures the machine and posts the report.
func (a *Agent) report(ctx context.Context) error {
	m, err := a.Meter.Measure(ctx)
	if err != nil {
		return err
	}
	b, err := json.Marshal(Report{Memory: m.Memory, Disk: m.Disk, CPU: m.CPU, GPUs: m.GPUs})
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, a.Broker.ResolveReference(&url.URL{Path: ReportPath}).String(), bytes.NewReader(b))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.hc.Do(req)
	if err != nil {
		return fmt.Errorf("node: reach the broker: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusNoContent {
		var e struct{ Error string }
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, maxReport))
		_ = json.Unmarshal(raw, &e)
		return fmt.Errorf("node: the broker refused the report (%d): %s", resp.StatusCode, e.Error)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	return nil
}
