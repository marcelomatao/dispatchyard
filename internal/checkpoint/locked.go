package checkpoint

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// ErrNotLocked is returned by NewLockedCopy for a bucket whose objects
// cannot be locked.
var ErrNotLocked = errors.New("checkpoint: the bucket does not have object lock turned on")

// ErrDiffers is returned by LockedCopy.Sync when the bucket already holds
// another checkpoint under the same name: the local and the locked copies
// disagree, and one of them was changed.
var ErrDiffers = errors.New("checkpoint: the locked copy differs from the local checkpoint")

// LockedCopyOptions say where the locked copies go.
type LockedCopyOptions struct {
	// Endpoint is the object store's URL; empty means AWS's own for Region.
	Endpoint string
	Region   string
	// Bucket must have object lock turned on, which is set when it is made.
	Bucket string
	// AccessKeyID and SecretAccessKey are the store's credentials.
	AccessKeyID, SecretAccessKey string
	// Lock is how long each copy may be neither overwritten nor deleted.
	Lock time.Duration
	// HTTPClient makes the requests; nil means the SDK's default.
	HTTPClient *http.Client
	// Now gives the time each lock starts from; nil means time.Now.
	Now func() time.Time
}

// LockedCopy copies checkpoints to an object store bucket, each locked in
// compliance mode, so that no one, the store's owner included, can
// overwrite or delete it until its lock ends.
type LockedCopy struct {
	client *s3.Client
	bucket string
	lock   time.Duration
	now    func() time.Time
}

// NewLockedCopy returns a LockedCopy for opts, after checking that the
// bucket has object lock turned on.
func NewLockedCopy(ctx context.Context, opts LockedCopyOptions) (*LockedCopy, error) {
	if opts.Bucket == "" || opts.Region == "" || opts.AccessKeyID == "" || opts.SecretAccessKey == "" || opts.Lock <= 0 {
		return nil, fmt.Errorf("%w: a locked copy needs a bucket, a region, credentials and a lock", ErrInvalid)
	}
	creds := aws.Credentials{AccessKeyID: opts.AccessKeyID, SecretAccessKey: opts.SecretAccessKey}
	o := s3.Options{
		Region:       opts.Region,
		UsePathStyle: opts.Endpoint != "",
		Credentials:  aws.CredentialsProviderFunc(func(context.Context) (aws.Credentials, error) { return creds, nil }),
	}
	if opts.Endpoint != "" {
		o.BaseEndpoint = aws.String(opts.Endpoint)
	}
	if opts.HTTPClient != nil {
		o.HTTPClient = opts.HTTPClient
	}
	l := &LockedCopy{client: s3.New(o), bucket: opts.Bucket, lock: opts.Lock, now: opts.Now}
	if l.now == nil {
		l.now = time.Now
	}
	out, err := l.client.GetObjectLockConfiguration(ctx, &s3.GetObjectLockConfigurationInput{Bucket: &l.bucket})
	if err != nil {
		return nil, fmt.Errorf("checkpoint: read the bucket's object lock: %w", err)
	}
	if out.ObjectLockConfiguration == nil || out.ObjectLockConfiguration.ObjectLockEnabled != types.ObjectLockEnabledEnabled {
		return nil, fmt.Errorf("%w: %s", ErrNotLocked, l.bucket)
	}
	return l, nil
}

// key is the name of customer's checkpoint at seq in the bucket.
func key(customer eventlog.CustomerID, seq uint64) string {
	return fmt.Sprintf("checkpoints/%s/%020d.ckpt", customer, seq)
}

// Sync copies every checkpoint of customer's in local that the bucket does
// not hold yet, and returns how many it copied. A copy is never
// overwritten: a name the bucket already holds is checked to hold the same
// checkpoint, or ErrDiffers.
func (l *LockedCopy) Sync(ctx context.Context, local Store, customer eventlog.CustomerID) (int, error) {
	all, err := local.List(ctx, customer)
	if err != nil {
		return 0, err
	}
	held, err := l.seqs(ctx, customer)
	if err != nil {
		return 0, err
	}
	n := 0
	for _, c := range all {
		if _, ok := slices.BinarySearch(held, c.Anchor.Seq); ok {
			continue
		}
		if err := l.put(ctx, c); err != nil {
			return n, err
		}
		n++
	}
	return n, nil
}

// put copies c, locked, unless its name is taken, in which case it checks
// that the copy there is c.
func (l *LockedCopy) put(ctx context.Context, c Checkpoint) error {
	k, body := key(c.Customer, c.Anchor.Seq), c.MarshalBinary()
	until := l.now().Add(l.lock).UTC()
	_, err := l.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: &l.bucket, Key: &k, Body: bytes.NewReader(body), IfNoneMatch: aws.String("*"),
		ContentType: aws.String("application/octet-stream"), ChecksumAlgorithm: types.ChecksumAlgorithmSha256,
		ObjectLockMode:            types.ObjectLockModeCompliance,
		ObjectLockRetainUntilDate: &until,
	})
	var api smithy.APIError
	if errors.As(err, &api) && (api.ErrorCode() == "PreconditionFailed" || api.ErrorCode() == "ConditionalRequestConflict") {
		got, err := l.read(ctx, k)
		if err != nil {
			return err
		}
		if !bytes.Equal(got, body) {
			return fmt.Errorf("%w: %s", ErrDiffers, k)
		}
		return nil
	}
	if err != nil {
		return fmt.Errorf("checkpoint: copy %s: %w", k, err)
	}
	return nil
}

// List returns customer's locked copies in seq order, as the bucket holds
// them.
func (l *LockedCopy) List(ctx context.Context, customer eventlog.CustomerID) ([]Checkpoint, error) {
	seqs, err := l.seqs(ctx, customer)
	if err != nil {
		return nil, err
	}
	out := make([]Checkpoint, 0, len(seqs))
	for _, seq := range seqs {
		b, err := l.read(ctx, key(customer, seq))
		if err != nil {
			return nil, err
		}
		c, err := UnmarshalCheckpoint(b)
		if err != nil || c.Customer != customer || c.Anchor.Seq != seq {
			return nil, fmt.Errorf("%w: %s", ErrMalformed, key(customer, seq))
		}
		out = append(out, c)
	}
	return out, nil
}

// seqs returns the seqs of customer's copies in the bucket, sorted.
func (l *LockedCopy) seqs(ctx context.Context, customer eventlog.CustomerID) ([]uint64, error) {
	prefix := fmt.Sprintf("checkpoints/%s/", customer)
	var out []uint64
	pages := s3.NewListObjectsV2Paginator(l.client, &s3.ListObjectsV2Input{Bucket: &l.bucket, Prefix: &prefix})
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, fmt.Errorf("checkpoint: list the locked copies: %w", err)
		}
		for _, o := range page.Contents {
			name := strings.TrimSuffix(strings.TrimPrefix(aws.ToString(o.Key), prefix), ".ckpt")
			if seq, err := strconv.ParseUint(name, 10, 64); err == nil && key(customer, seq) == aws.ToString(o.Key) {
				out = append(out, seq)
			}
		}
	}
	slices.Sort(out)
	return out, nil
}

// maxCheckpoint bounds what read takes from the bucket.
const maxCheckpoint = 64 << 10

func (l *LockedCopy) read(ctx context.Context, k string) ([]byte, error) {
	out, err := l.client.GetObject(ctx, &s3.GetObjectInput{Bucket: &l.bucket, Key: &k})
	if err != nil {
		return nil, fmt.Errorf("checkpoint: read %s: %w", k, err)
	}
	defer func() { _ = out.Body.Close() }()
	b, err := io.ReadAll(io.LimitReader(out.Body, maxCheckpoint+1))
	if err != nil || len(b) > maxCheckpoint {
		return nil, fmt.Errorf("checkpoint: read %s: %w", k, cmpErr(err))
	}
	return b, nil
}

func cmpErr(err error) error {
	if err != nil {
		return err
	}
	return ErrMalformed
}
