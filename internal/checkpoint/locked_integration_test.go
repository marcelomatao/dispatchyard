//go:build integration

package checkpoint

import (
	"bytes"
	"context"
	"crypto/rand"
	"errors"
	"io"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// lockedStore returns the options of the test object store, which must
// support object lock, from DISPATCHYARD_TEST_S3_ENDPOINT,
// DISPATCHYARD_TEST_S3_ACCESS_KEY and DISPATCHYARD_TEST_S3_SECRET_KEY; the
// test skips without them. CI's object-store job runs versitygw for it.
func lockedStore(t *testing.T) LockedCopyOptions {
	t.Helper()
	endpoint := os.Getenv("DISPATCHYARD_TEST_S3_ENDPOINT")
	if endpoint == "" {
		t.Skip("set DISPATCHYARD_TEST_S3_ENDPOINT, DISPATCHYARD_TEST_S3_ACCESS_KEY and " +
			"DISPATCHYARD_TEST_S3_SECRET_KEY to an object store with object lock to run this test")
	}
	return LockedCopyOptions{Endpoint: endpoint, Region: "us-east-1", AccessKeyID: os.Getenv("DISPATCHYARD_TEST_S3_ACCESS_KEY"),
		SecretAccessKey: os.Getenv("DISPATCHYARD_TEST_S3_SECRET_KEY"), Lock: time.Hour}
}

// newBucket makes a bucket of its own for the test, with object lock
// turned on when locked, and returns its name.
func newBucket(t *testing.T, opts LockedCopyOptions, locked bool) string {
	t.Helper()
	name := "dy-" + strings.ToLower(rand.Text()[:12])
	_, err := rawClient(opts).CreateBucket(t.Context(), &s3.CreateBucketInput{Bucket: &name,
		ObjectLockEnabledForBucket: aws.Bool(locked)})
	if err != nil {
		t.Fatal(err)
	}
	return name
}

// rawClient reaches the store as anyone with its keys could, beside
// LockedCopy.
func rawClient(opts LockedCopyOptions) *s3.Client {
	creds := aws.Credentials{AccessKeyID: opts.AccessKeyID, SecretAccessKey: opts.SecretAccessKey}
	return s3.New(s3.Options{Region: opts.Region, BaseEndpoint: aws.String(opts.Endpoint), UsePathStyle: true,
		Credentials: aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return creds, nil })})
}

// Checkpoints copied to a bucket with object lock cannot be deleted or
// have their lock shortened before it ends, and a copy written over them
// is found out, since the locked version stays.
func TestIntegrationLockedCopies(t *testing.T) {
	opts := lockedStore(t)
	ctx := t.Context()
	unlocked := opts
	unlocked.Bucket = newBucket(t, opts, false)
	if _, err := NewLockedCopy(ctx, unlocked); err == nil {
		t.Error("a bucket without object lock was taken")
	}
	opts.Bucket = newBucket(t, opts, true)
	l, err := NewLockedCopy(ctx, opts)
	if err != nil {
		t.Fatal(err)
	}
	signer, err := GenerateKey(t.TempDir(), "checkpoint")
	if err != nil {
		t.Fatal(err)
	}
	const acme eventlog.CustomerID = "acme"
	local := NewMemoryStore()
	for seq := range uint64(2) {
		c, err := signer.Sign(acme, eventlog.Anchor{Seq: seq + 1, Hash: [32]byte{byte(seq + 1)}}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := local.Append(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	if n, err := l.Sync(ctx, local, acme); err != nil || n != 2 {
		t.Fatalf("first sync copied %d, %v; want 2", n, err)
	}
	if n, err := l.Sync(ctx, local, acme); err != nil || n != 0 {
		t.Errorf("second sync copied %d, %v; want none", n, err)
	}
	copies, err := l.List(ctx, acme)
	want, _ := local.List(ctx, acme)
	if err != nil || len(copies) != 2 || !bytes.Equal(copies[1].MarshalBinary(), want[1].MarshalBinary()) {
		t.Fatalf("the locked copies are %v, %v; want the two checkpoints", copies, err)
	}

	raw := rawClient(opts)
	k := key(acme, 1)
	ret, err := raw.GetObjectRetention(ctx, &s3.GetObjectRetentionInput{Bucket: &opts.Bucket, Key: &k})
	if err != nil || ret.Retention.Mode != types.ObjectLockRetentionModeCompliance ||
		ret.Retention.RetainUntilDate.Before(time.Now().Add(50*time.Minute)) {
		t.Errorf("the copy's lock is %+v, %v; want compliance for an hour", ret, err)
	}
	head, err := raw.HeadObject(ctx, &s3.HeadObjectInput{Bucket: &opts.Bucket, Key: &k})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := raw.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &opts.Bucket, Key: &k, VersionId: head.VersionId}); err == nil {
		t.Error("the locked copy was deleted before its lock ended")
	}
	if _, err := raw.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: &opts.Bucket, Key: &k, VersionId: head.VersionId,
		BypassGovernanceRetention: aws.Bool(true)}); err == nil {
		t.Error("the locked copy was deleted by bypassing governance; compliance allows no bypass")
	}
	sooner := time.Now().Add(time.Minute)
	if _, err := raw.PutObjectRetention(ctx, &s3.PutObjectRetentionInput{Bucket: &opts.Bucket, Key: &k,
		VersionId: head.VersionId, Retention: &types.ObjectLockRetention{Mode: types.ObjectLockRetentionModeCompliance,
			RetainUntilDate: &sooner}}); err == nil {
		t.Error("the lock was shortened")
	}
	// Someone with the keys writes another object over the name: the locked
	// version stays, and the next sync finds the copies disagree.
	if _, err := raw.PutObject(ctx, &s3.PutObjectInput{Bucket: &opts.Bucket, Key: &k,
		Body: bytes.NewReader([]byte("forged")), ChecksumAlgorithm: types.ChecksumAlgorithmSha256}); err != nil {
		t.Fatalf("write over the name: %v", err)
	}
	if err := l.put(ctx, want[0]); !errors.Is(err, ErrDiffers) {
		t.Errorf("a copy over the locked one: put gives %v, want ErrDiffers", err)
	}
	orig, err := raw.GetObject(ctx, &s3.GetObjectInput{Bucket: &opts.Bucket, Key: &k, VersionId: head.VersionId})
	if err != nil {
		t.Fatalf("the locked version is gone: %v", err)
	}
	defer func() { _ = orig.Body.Close() }()
	if b, err := io.ReadAll(orig.Body); err != nil || !bytes.Equal(b, want[0].MarshalBinary()) {
		t.Errorf("the locked version reads %q, %v; want the checkpoint", b, err)
	}
}
