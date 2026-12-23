//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"fmt"
	"maps"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"sync"
	"syscall"
	"testing"
	"text/template"
	"time"
)

// dexImage is the Dex container CI runs, pinned by digest: the image index
// of ghcr.io/dexidp/dex:v2.46.1, read from the registry on 2026-12-18.
const dexImage = "ghcr.io/dexidp/dex:v2.46.1@sha256:" +
	"65b72ca0f4b0bf6d4ada84ec21da8851782563404ac7b8f926923d27ceced9ab"

// dexBinEnv names a Dex binary to run instead of the container, for running
// this test where there is no Docker daemon. Build it from the same tag.
const dexBinEnv = "DISPATCHYARD_TEST_DEX_BIN"

// The test client at Dex. The secret is a placeholder for this test only.
const (
	dexClientID     = "dispatchyard"
	dexClientSecret = "e2e-test-client-secret"
)

// testCA is a certificate authority made for one test, which signs the
// certificates of Dex and the broker so each can trust the other.
type testCA struct {
	cert    *x509.Certificate
	key     *ecdsa.PrivateKey
	pool    *x509.CertPool
	pemFile string
}

func newTestCA(t *testing.T, dir string) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "dispatchyard e2e test CA"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(2 * time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	ca := &testCA{cert: cert, key: key, pool: x509.NewCertPool(), pemFile: filepath.Join(dir, "ca.crt")}
	ca.pool.AddCert(cert)
	writePEM(t, ca.pemFile, "CERTIFICATE", der)
	return ca
}

// issue writes a server certificate for 127.0.0.1 and its key to
// dir/name.crt and dir/name.key.
func (ca *testCA) issue(t *testing.T, dir, name string) (certFile, keyFile string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, big.NewInt(1<<62))
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial,
		Subject:      pkix.Name{CommonName: name},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().Add(2 * time.Hour),
		IPAddresses:  []net.IP{net.IPv4(127, 0, 0, 1)},
		KeyUsage:     x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	certFile, keyFile = filepath.Join(dir, name+".crt"), filepath.Join(dir, name+".key")
	writePEM(t, certFile, "CERTIFICATE", der)
	writePEM(t, keyFile, "PRIVATE KEY", keyDER)
	return certFile, keyFile
}

func writePEM(t *testing.T, path, typ string, der []byte) {
	t.Helper()
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: typ, Bytes: der}), 0o600); err != nil {
		t.Fatal(err)
	}
}

// freeAddr returns a loopback address with a port that was free a moment
// ago, for Dex and Keycloak, which bind the port named in their own config
// and issuer. Another program can take it before they do; a broker never
// binds one: it starts behind holdAddr.
func freeAddr(t *testing.T) string {
	t.Helper()
	var lc net.ListenConfig
	l, err := lc.Listen(t.Context(), "tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := l.Addr().String()
	if err := l.Close(); err != nil {
		t.Fatal(err)
	}
	return addr
}

// dex is a running Dex.
type dex struct {
	issuer string
}

// startDex runs Dex on dexAddr with a TLS certificate from ca and one
// client whose callback is on brokerAddr, until the test ends. It runs the
// binary DISPATCHYARD_TEST_DEX_BIN names, or else the pinned container when
// a Docker daemon answers. With neither it skips the test, except in CI,
// where it fails it.
func startDex(t *testing.T, dir string, ca *testCA, dexAddr, brokerAddr string) *dex {
	t.Helper()
	return startDexWith(t, dir, ca, dexAddr, brokerAddr, nil)
}

// startDexWith is startDex with more values for the config template, such
// as MockCallback.
func startDexWith(t *testing.T, dir string, ca *testCA, dexAddr, brokerAddr string, more map[string]string) *dex {
	t.Helper()
	bin := os.Getenv(dexBinEnv)
	if bin == "" && !dockerAnswers(t) {
		if os.Getenv("CI") == "true" {
			t.Fatalf("no Dex to sign in with: CI needs a Docker daemon to run %s", dexImage)
		}
		t.Skipf("no Dex to sign in with: start a Docker daemon, or set %s to a Dex v2.46.1 binary", dexBinEnv)
	}
	ca.issue(t, dir, "dex")
	cfg := filepath.Join(dir, "dex.yaml")
	values := map[string]string{
		"DexAddr": dexAddr, "BrokerAddr": brokerAddr, "Dir": dir, "ClientSecret": dexClientSecret,
	}
	maps.Copy(values, more)
	writeDexConfig(t, cfg, values)

	ctx, cancel := context.WithCancel(context.WithoutCancel(t.Context()))
	var cmd *exec.Cmd
	name := "dispatchyard-e2e-dex-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	if bin != "" {
		cmd = exec.CommandContext(ctx, bin, "serve", cfg)
	} else {
		pull := exec.CommandContext(t.Context(), "docker", "pull", "--quiet", dexImage)
		if out, err := pull.CombinedOutput(); err != nil {
			t.Fatalf("docker pull %s: %v\n%s", dexImage, err, out)
		}
		cmd = exec.CommandContext(ctx, "docker", "run", "--rm", "--name", name,
			"--network", "host", "--user", fmt.Sprintf("%d:%d", os.Getuid(), os.Getgid()),
			"--volume", dir+":"+dir+":ro", "--entrypoint", "/usr/local/bin/dex",
			dexImage, "serve", cfg)
	}
	var out syncBuffer
	cmd.Stdout, cmd.Stderr = &out, &out
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 10 * time.Second
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() {
		if bin == "" {
			_ = exec.CommandContext(context.Background(), "docker", "rm", "--force", name).Run()
		}
		cancel()
		_ = cmd.Wait()
		if t.Failed() {
			t.Logf("Dex's log:\n%s", out.String())
		}
	})

	d := &dex{issuer: "https://" + dexAddr + "/dex"}
	client := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca.pool}}}
	defer client.CloseIdleConnections()
	waitCtx, stop := context.WithTimeout(t.Context(), time.Minute)
	defer stop()
	tick := time.NewTicker(200 * time.Millisecond)
	defer tick.Stop()
	for {
		if dexAnswers(waitCtx, client, d.issuer) {
			return d
		}
		select {
		case <-waitCtx.Done():
			t.Fatalf("Dex did not answer at %s within a minute:\n%s", d.issuer, out.String())
		case <-tick.C:
		}
	}
}

// dockerAnswers reports whether a Docker daemon answers.
func dockerAnswers(t *testing.T) bool {
	if _, err := exec.LookPath("docker"); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	return exec.CommandContext(ctx, "docker", "version", "--format", "{{.Server.Version}}").Run() == nil
}

func dexAnswers(ctx context.Context, client *http.Client, issuer string) bool {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, issuer+"/.well-known/openid-configuration", nil)
	if err != nil {
		return false
	}
	resp, err := client.Do(req)
	if err != nil {
		return false
	}
	_ = resp.Body.Close()
	return resp.StatusCode == http.StatusOK
}

func writeDexConfig(t *testing.T, path string, values map[string]string) {
	t.Helper()
	tmpl, err := template.ParseFiles(filepath.Join("testdata", "dex.yaml.tmpl"))
	if err != nil {
		t.Fatal(err)
	}
	var b bytes.Buffer
	if err := tmpl.Execute(&b, values); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}
}

// syncBuffer is a bytes.Buffer safe for a process's output and a reader.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}
