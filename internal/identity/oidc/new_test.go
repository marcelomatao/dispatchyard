package oidc

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestNewRefusesIncompleteConfig(t *testing.T) {
	good := Config{
		Issuer: "https://id.example.test", ClientID: testClientID,
		ClientSecret: "test-secret-xyzzy", PublicURL: testPublicURL,
	}
	tests := []struct {
		name string
		edit func(*Config)
	}{
		{"no issuer", func(c *Config) { c.Issuer = "" }},
		{"no client id", func(c *Config) { c.ClientID = "" }},
		{"no client secret", func(c *Config) { c.ClientSecret = "" }},
		{"no public URL", func(c *Config) { c.PublicURL = "" }},
		{"http public URL", func(c *Config) { c.PublicURL = "http://dy.example.test" }},
		{"public URL with a path", func(c *Config) { c.PublicURL = testPublicURL + "/dy" }},
		{"a login key of 16 bytes", func(c *Config) { c.LoginKey = make([]byte, 16) }},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			c := good
			tc.edit(&c)
			_, err := New(t.Context(), c)
			if !errors.Is(err, ErrConfig) {
				t.Fatalf("New() error = %v, want ErrConfig", err)
			}
			if strings.Contains(err.Error(), "xyzzy") {
				t.Errorf("the error shows the client secret: %v", err)
			}
		})
	}
}

func TestNewFailsWhenTheProviderIsUnreachable(t *testing.T) {
	p := newFakeProvider(t, time.Now)
	issuer := p.issuer()
	p.srv.Close()
	_, err := New(t.Context(), Config{
		Issuer: issuer, ClientID: testClientID, ClientSecret: testClientSecret,
		PublicURL: testPublicURL,
	})
	if err == nil {
		t.Fatal("New() = nil error with the provider down")
	}
}

func TestNewReadsTheProvider(t *testing.T) {
	p := newFakeProvider(t, time.Now)
	a, err := New(t.Context(), Config{
		Issuer: p.issuer(), ClientID: testClientID, ClientSecret: testClientSecret,
		PublicURL: testPublicURL + "/", HTTPClient: p.srv.Client(),
	})
	if err != nil {
		t.Fatalf("New() error = %v", err)
	}
	if got, want := a.oauth.RedirectURL, testPublicURL+"/auth/callback"; got != want {
		t.Errorf("redirect URL = %q, want %q", got, want)
	}
	if got, want := a.oauth.Endpoint.AuthURL, p.issuer()+"/auth"; got != want {
		t.Errorf("authorization endpoint = %q, want %q", got, want)
	}
	if a.idle != DefaultIdleTimeout || a.absolute != DefaultAbsoluteTimeout {
		t.Errorf("lifetimes = %v, %v; want the defaults", a.idle, a.absolute)
	}
}

func TestProviderAnswersAreBounded(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write(make([]byte, 2*maxProviderResponse))
	}))
	defer srv.Close()
	c := limitedClient(srv.Client())
	if c.Timeout != providerTimeout {
		t.Errorf("timeout = %v, want %v", c.Timeout, providerTimeout)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, srv.URL, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	n, err := io.Copy(io.Discard, resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	if n != maxProviderResponse {
		t.Errorf("read %d bytes, want the cut-off at %d", n, maxProviderResponse)
	}
}
