// Package notify tells people, through a notifier plugin, of each blocker
// that needs a person: its question and its page on the board, never its
// evidence.
package notify

import (
	"context"
	"log/slog"
	"net/url"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/types/known/timestamppb"

	notifierv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/notifier/v1"
	"github.com/marcelomatao/dispatchyard/internal/blocker"
)

// Bounds of the notices under way.
const (
	maxUnderWay = 16
	timeout     = 15 * time.Second
)

// Notifier sends notices to a notifier plugin, each on its own, so that
// raising a blocker never waits for one.
type Notifier struct {
	client notifierv1.NotifierClient
	board  string
	log    *slog.Logger
	slots  chan struct{}
	wg     sync.WaitGroup
}

// New returns a notifier that sends through client. publicURL is the
// broker's address, for links to the board; empty sends no link.
func New(client notifierv1.NotifierClient, publicURL string, log *slog.Logger) *Notifier {
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	return &Notifier{client: client, board: strings.TrimSuffix(publicURL, "/"), log: log,
		slots: make(chan struct{}, maxUnderWay)}
}

// Raised sends a notice of b if only a person may answer it. With too
// many under way, it drops the notice and says so in the log: the board
// still shows the blocker.
func (n *Notifier) Raised(ctx context.Context, b blocker.Blocker) {
	if b.Level != blocker.LevelD {
		return
	}
	req := &notifierv1.NotifyRequest{
		BlockerId: b.ID, Customer: string(b.Customer), Level: b.Level.String(), Question: b.Question,
	}
	if !b.Deadline.IsZero() {
		req.Deadline = timestamppb.New(b.Deadline)
	}
	if n.board != "" {
		req.Link = n.board + "/board/blockers/" + url.PathEscape(b.ID) + "?" +
			url.Values{"customer": {string(b.Customer)}}.Encode()
	}
	select {
	case n.slots <- struct{}{}:
	default:
		n.log.WarnContext(ctx, "too many notices under way; one dropped", "blocker", b.ID)
		return
	}
	n.wg.Go(func() {
		defer func() { <-n.slots }()
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), timeout)
		defer cancel()
		if _, err := n.client.Notify(ctx, req); err != nil {
			// The plugin's error names what failed, never the question.
			n.log.ErrorContext(ctx, "notify of a blocker", "blocker", b.ID, "code", status.Code(err).String(),
				"err", status.Convert(err).Message())
		}
	})
}

// Wait waits for the notices under way.
func (n *Notifier) Wait() { n.wg.Wait() }
