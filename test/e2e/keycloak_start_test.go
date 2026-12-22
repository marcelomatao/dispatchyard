//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"text/template"
	"time"
)

// keycloakImage is the Keycloak container CI runs, pinned by digest: the
// image index of keycloak/keycloak:26.8.2 (the newest release at least 7
// days old), read from Docker Hub's registry on 2026-12-20, where Keycloak
// publishes the same image it publishes at quay.io. CI pulls it from
// quay.io by this digest, so a different image there fails the pull.
const keycloakImage = "quay.io/keycloak/keycloak:26.8.2@sha256:" +
	"8671e6d0c04be1cbad611282a4f01180c548af08a2b028686b00245e90c24406"

// keycloakBinEnv names the kc.sh of a Keycloak 26.8.2 distribution to run
// instead of the container, where there is no Docker daemon. The test
// writes its realm into that distribution's data/import directory.
const keycloakBinEnv = "DISPATCHYARD_TEST_KEYCLOAK_BIN"

// keycloakRealm is the realm keycloak-realm.json holds.
const keycloakRealm = "dispatchyard"

// keycloakRealmFile is the name the realm is imported from, which Keycloak
// requires to be the realm's name followed by -realm.json.
const keycloakRealmFile = keycloakRealm + "-realm.json"

// keycloak is a running Keycloak with the test realm.
type keycloak struct {
	issuer        string
	tokenEndpoint string
	secrets       map[string]string
	client        *http.Client
}

// startKeycloak runs Keycloak in development mode on addr, over https with a
// certificate from ca, with the realm in testdata/keycloak-realm.json filled
// in from values, until the test ends. secrets are the clients' secrets by
// client id. It runs the kc.sh DISPATCHYARD_TEST_KEYCLOAK_BIN names, or else
// the pinned container when a Docker daemon answers. With neither it skips
// the test, except in CI, where it fails it.
func startKeycloak(t *testing.T, dir string, ca *testCA, addr string, values, secrets map[string]string) *keycloak {
	t.Helper()
	bin := os.Getenv(keycloakBinEnv)
	if bin == "" && !dockerAnswers(t) {
		if os.Getenv("CI") == "true" {
			t.Fatalf("no Keycloak to get agent tokens from: CI needs a Docker daemon to run %s", keycloakImage)
		}
		t.Skipf("no Keycloak to get agent tokens from: start a Docker daemon, or set %s to the kc.sh of Keycloak 26.8.2",
			keycloakBinEnv)
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile := ca.issue(t, dir, "keycloak")
	importDir := filepath.Join(dir, "keycloak-import")
	if bin != "" {
		importDir = filepath.Join(filepath.Dir(bin), "..", "data", "import")
	}
	if err := os.MkdirAll(importDir, 0o700); err != nil {
		t.Fatal(err)
	}
	writeKeycloakRealm(t, filepath.Join(importDir, keycloakRealmFile), values)

	args := []string{
		"start-dev", "--db=dev-mem", "--import-realm",
		"--http-enabled=false", "--https-port=" + port,
		"--https-certificate-file=" + certFile, "--https-certificate-key-file=" + keyFile,
		"--hostname=https://" + addr,
	}
	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	var cmd *exec.Cmd
	name := "dispatchyard-e2e-keycloak-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if bin != "" {
		cmd = exec.CommandContext(ctx, bin, args...)
	} else {
		pull := exec.CommandContext(t.Context(), "docker", "pull", "--quiet", keycloakImage)
		if out, err := pull.CombinedOutput(); err != nil {
			t.Fatalf("docker pull %s: %v\n%s", keycloakImage, err, out)
		}
		// The image's files belong to group 0 and are group-writable, so
		// Keycloak runs as the test's own user in group 0: it can then read
		// the test's owner-only certificate key and realm.
		cmd = exec.CommandContext(ctx, "docker", append([]string{
			"run", "--rm", "--name", name, "--network", "host",
			"--user", fmt.Sprintf("%d:0", os.Getuid()),
			"--volume", dir + ":" + dir + ":ro",
			"--volume", importDir + ":/opt/keycloak/data/import:ro",
			keycloakImage,
		}, args...)...)
	}
	var out syncBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() {
		defer close(exited)
		_ = cmd.Wait()
	}()
	t.Cleanup(func() {
		if bin == "" {
			_ = exec.CommandContext(context.Background(), "docker", "rm", "--force", name).Run()
		}
		cancel()
		<-exited
		if t.Failed() {
			t.Logf("Keycloak's log:\n%s", out.String())
		}
	})

	kc := &keycloak{
		issuer:  "https://" + addr + "/realms/" + keycloakRealm,
		secrets: secrets,
		client:  &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca.pool, MinVersion: tls.VersionTLS12}}},
	}
	t.Cleanup(kc.client.CloseIdleConnections)
	waitCtx, stop := context.WithTimeout(t.Context(), 3*time.Minute)
	defer stop()
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	for {
		if kc.tokenEndpoint = kc.discover(waitCtx); kc.tokenEndpoint != "" {
			return kc
		}
		select {
		case <-exited:
			t.Fatalf("Keycloak exited before it served the realm at %s:\n%s", kc.issuer, out.String())
		case <-waitCtx.Done():
			t.Fatalf("Keycloak did not serve the realm at %s within three minutes:\n%s", kc.issuer, out.String())
		case <-tick.C:
		}
	}
}

// discover returns the realm's token endpoint from its OpenID Connect
// metadata, as an agent finds it from the issuer the broker names, or ""
// while Keycloak is not serving the realm.
func (kc *keycloak) discover(ctx context.Context) string {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, kc.issuer+"/.well-known/openid-configuration", nil)
	if err != nil {
		return ""
	}
	resp, err := kc.client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	var doc struct {
		Issuer        string `json:"issuer"`
		TokenEndpoint string `json:"token_endpoint"`
	}
	if resp.StatusCode != http.StatusOK || json.NewDecoder(resp.Body).Decode(&doc) != nil || doc.Issuer != kc.issuer {
		return ""
	}
	return doc.TokenEndpoint
}

// token gets an access token for clientID with the client credentials
// grant, asking for scope when it is not empty, or fails the test.
func (kc *keycloak) token(t *testing.T, clientID, scope string) string {
	t.Helper()
	form := url.Values{"grant_type": {"client_credentials"}}
	if scope != "" {
		form.Set("scope", scope)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, kc.tokenEndpoint,
		strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.SetBasicAuth(url.QueryEscape(clientID), url.QueryEscape(kc.secrets[clientID]))
	resp, err := kc.client.Do(req)
	if err != nil {
		t.Fatalf("token for %s: %v", clientID, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if err != nil {
		t.Fatal(err)
	}
	var tok struct {
		AccessToken string `json:"access_token"`
		TokenType   string `json:"token_type"`
	}
	if resp.StatusCode != http.StatusOK || json.Unmarshal(body, &tok) != nil || tok.AccessToken == "" {
		// An error answer holds error and error_description, no secret.
		t.Fatalf("token for %s = %d, want 200 with an access token:\n%s", clientID, resp.StatusCode, errorOnly(body))
	}
	if !strings.EqualFold(tok.TokenType, "Bearer") {
		t.Errorf("token for %s has token_type %q, want Bearer", clientID, tok.TokenType)
	}
	return tok.AccessToken
}

// errorOnly returns the error fields of a token endpoint's JSON answer, so
// a failure never prints a token.
func errorOnly(body []byte) string {
	var e struct {
		Error       string `json:"error"`
		Description string `json:"error_description"`
	}
	if json.Unmarshal(body, &e) != nil {
		return "(not JSON)"
	}
	return e.Error + ": " + e.Description
}

// tokenParts returns the names of a JWT's header fields and claims, sorted,
// and its exp, without checking its signature. The names say what a
// provider sends without showing any value.
func tokenParts(t *testing.T, raw string) (header, claims []string, exp time.Time) {
	t.Helper()
	parts := strings.Split(raw, ".")
	if len(parts) != 3 {
		t.Fatalf("the access token has %d parts, want a JWS with 3", len(parts))
	}
	decode := func(part string) map[string]json.RawMessage {
		b, err := base64.RawURLEncoding.DecodeString(part)
		if err != nil {
			t.Fatalf("the access token is not base64url: %v", err)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal(b, &m); err != nil {
			t.Fatalf("the access token's part is not a JSON object: %v", err)
		}
		return m
	}
	h, c := decode(parts[0]), decode(parts[1])
	var unix int64
	if err := json.Unmarshal(c["exp"], &unix); err != nil {
		t.Fatalf("the access token has no numeric exp: %v", err)
	}
	return slices.Sorted(maps.Keys(h)), slices.Sorted(maps.Keys(c)), time.Unix(unix, 0)
}

// tokenType returns the typ header of a JWT, or "" without one.
func tokenType(t *testing.T, raw string) string {
	t.Helper()
	head, _, _ := strings.Cut(raw, ".")
	b, err := base64.RawURLEncoding.DecodeString(head)
	if err != nil {
		t.Fatalf("the access token's header is not base64url: %v", err)
	}
	var h struct {
		Type string `json:"typ"`
	}
	if err := json.Unmarshal(b, &h); err != nil {
		t.Fatalf("the access token's header is not JSON: %v", err)
	}
	return h.Type
}

func writeKeycloakRealm(t *testing.T, path string, values map[string]string) {
	t.Helper()
	tmpl, err := template.ParseFiles(filepath.Join("testdata", "keycloak-realm.json"))
	if err != nil {
		t.Fatal(err)
	}
	tmpl.Option("missingkey=error")
	var b bytes.Buffer
	if err := tmpl.Execute(&b, values); err != nil {
		t.Fatal(err)
	}
	if !json.Valid(b.Bytes()) {
		t.Fatal("the realm is not valid JSON once filled in")
	}
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}
