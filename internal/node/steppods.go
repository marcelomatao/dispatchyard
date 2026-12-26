package node

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// StepPods knows which pods run steps, from someone other than the brokers.
type StepPods interface {
	// UIDs returns the uids of the pods that run steps.
	UIDs(ctx context.Context) (map[string]bool, error)
}

// ErrNoStepPods is Run's error when it is to hold pods and has no StepPods.
var ErrNoStepPods = errors.New("node: nothing says which pods run steps")

// stepPodLabel is the label the Kubernetes runner puts on each step's pod.
const stepPodLabel = "app.kubernetes.io/managed-by=dispatchyard"

// Bounds of a read of the steps' pods.
const (
	podsPage       = 500
	maxPodsPage    = 8 << 20
	stepPodTimeout = 10 * time.Second
)

// KubeStepPods reads which pods run steps from the cluster's API server: the
// ones with the runner's label in the namespace that steps run in. It reads
// their names and labels only, with a service account that may list pods there.
type KubeStepPods struct {
	// API is the API server's https address, and Namespace the steps'.
	API       *url.URL
	Namespace string
	// ServiceAccount is the folder of the account's token and the cluster's
	// certificate, as the kubelet mounts them.
	ServiceAccount string
}

// UIDs lists the steps' pods.
func (k *KubeStepPods) UIDs(ctx context.Context) (map[string]bool, error) {
	ctx, cancel := context.WithTimeout(ctx, stepPodTimeout)
	defer cancel()
	// Both are read each time: the kubelet renews them.
	token, err := os.ReadFile(filepath.Join(k.ServiceAccount, "token"))
	if err != nil {
		return nil, fmt.Errorf("node: the service account: %w", err)
	}
	ca, err := os.ReadFile(filepath.Join(k.ServiceAccount, "ca.crt"))
	if err != nil {
		return nil, fmt.Errorf("node: the service account: %w", err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		return nil, fmt.Errorf("node: %s holds no certificate", filepath.Join(k.ServiceAccount, "ca.crt"))
	}
	hc := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: roots}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	defer hc.CloseIdleConnections()
	uids := map[string]bool{}
	for next := ""; ; {
		if next, err = k.page(ctx, hc, strings.TrimSpace(string(token)), next, uids); err != nil {
			return nil, fmt.Errorf("node: list the steps' pods: %w", err)
		}
		if next == "" {
			return uids, nil
		}
	}
}

// page adds one page of the steps' pods to uids, and returns where the next
// one starts, or nothing after the last.
func (k *KubeStepPods) page(ctx context.Context, hc *http.Client, token, from string, uids map[string]bool) (string, error) {
	u := *k.API
	u.Path = "/api/v1/namespaces/" + k.Namespace + "/pods"
	q := url.Values{"labelSelector": {stepPodLabel}, "limit": {fmt.Sprint(podsPage)}}
	if from != "" {
		q.Set("continue", from)
	}
	u.RawQuery = q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json;as=PartialObjectMetadataList;g=meta.k8s.io;v=v1")
	resp, err := hc.Do(req)
	if err != nil {
		return "", err
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("the API server answered %s", resp.Status)
	}
	var list struct {
		Metadata struct {
			Continue string `json:"continue"`
		} `json:"metadata"`
		Items []struct {
			Metadata struct {
				UID string `json:"uid"`
			} `json:"metadata"`
		} `json:"items"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxPodsPage)).Decode(&list); err != nil {
		return "", err
	}
	for _, p := range list.Items {
		uids[p.Metadata.UID] = true
	}
	return list.Metadata.Continue, nil
}
