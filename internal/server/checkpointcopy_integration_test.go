//go:build integration

package server

import (
	"context"
	"crypto/rand"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"

	"github.com/marcelomatao/dispatchyard/internal/checkpoint"
	"github.com/marcelomatao/dispatchyard/internal/store/memory"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

// A server with a locked bucket copies each checkpoint there after taking
// it, the final one included. It runs against the object store named by
// DISPATCHYARD_TEST_S3_ENDPOINT, and skips without it.
func TestIntegrationCheckpointsAreCopiedToALockedBucket(t *testing.T) {
	endpoint := os.Getenv("DISPATCHYARD_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("set DISPATCHYARD_TEST_S3_ENDPOINT, DISPATCHYARD_TEST_S3_ACCESS_KEY and " +
			"DISPATCHYARD_TEST_S3_SECRET_KEY to an object store with object lock to run this test")
	}
	opts := checkpoint.LockedCopyOptions{Endpoint: endpoint, Region: "us-east-1", Lock: time.Hour,
		Bucket: "dy-" + strings.ToLower(rand.Text()[:12]), AccessKeyID: os.Getenv("DISPATCHYARD_TEST_S3_ACCESS_KEY"),
		SecretAccessKey: os.Getenv("DISPATCHYARD_TEST_S3_SECRET_KEY")}
	creds := aws.Credentials{AccessKeyID: opts.AccessKeyID, SecretAccessKey: opts.SecretAccessKey}
	raw := s3.New(s3.Options{Region: opts.Region, BaseEndpoint: aws.String(endpoint), UsePathStyle: true,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return creds, nil })})
	if _, err := raw.CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: &opts.Bucket,
		ObjectLockEnabledForBucket: aws.Bool(true)}); err != nil {
		t.Fatal(err)
	}
	locked, err := checkpoint.NewLockedCopy(t.Context(), opts)
	if err != nil {
		t.Fatal(err)
	}

	store, cps := memory.New(), checkpoint.NewMemoryStore()
	signer, _ := testCheckpointSigner(t)
	ticks := make(chan time.Time)
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan Addrs, 1)
	result := make(chan error, 1)
	go func() {
		result <- Run(ctx, Config{
			GRPCAddr: "127.0.0.1:0", HTTPAddr: "127.0.0.1:0", MetricsAddr: "",
			Authenticator: aViewer, Version: "test", Sessions: AgentSessions{Store: store},
			Checkpoints: Checkpoints{Signer: signer, Store: cps, Copy: locked, Policy: checkpoint.Policy{Every: 3}, Ticks: ticks},
			Ready:       func(a Addrs) { ready <- a },
		})
	}()
	select {
	case <-ready:
	case err := <-result:
		t.Fatalf("Run returned before ready: %v", err)
	}
	local := mcptransport.LocalCustomer
	appendTestEvents(t, store, local, 2)
	tickTwice(ticks)
	if got := checkpointSeqs(t, locked, local); got != "[2]" {
		t.Errorf("copies at %s while running, want [2]", got)
	}
	appendTestEvents(t, store, local, 2)
	cancel()
	if err := <-result; err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got, want := checkpointSeqs(t, locked, local), checkpointSeqs(t, cps, local); got != want || got != "[2 4]" {
		t.Errorf("copies at %s after the stop, want the checkpoints' %s, [2 4]", got, want)
	}
}
