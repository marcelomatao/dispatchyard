package checkpoint

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// ErrNotLocked is returned by NewLockedCopy for a bucket whose objects
// cannot be locked.
var ErrNotLocked = errors.New("checkpoint: the bucket does not have object lock turned on")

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
