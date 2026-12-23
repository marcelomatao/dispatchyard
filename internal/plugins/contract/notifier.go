package contract

import (
	"testing"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"

	notifierv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/notifier/v1"
)

// Notifier checks the notifier protocol's promises against a notifier
// plugin that can reach where it posts:
//   - a blocker that needs a person is told;
//   - a request that names no blocker, no customer or no question is
//     InvalidArgument, and tells no one.
func Notifier(t *testing.T, conn grpc.ClientConnInterface) {
	t.Helper()
	describes(t, conn, "notifier")
	n := notifierv1.NewNotifierClient(conn)
	good := func() *notifierv1.NotifyRequest {
		return &notifierv1.NotifyRequest{BlockerId: "blk_CONTRACT1", Customer: "acme", Level: "D", Question: "Ship it?"}
	}
	if _, err := n.Notify(ctx(t), good()); err != nil {
		t.Errorf("Notify of a blocker: %v", err)
	}
	for what, change := range map[string]func(*notifierv1.NotifyRequest){
		"no blocker":  func(r *notifierv1.NotifyRequest) { r.BlockerId = "" },
		"no customer": func(r *notifierv1.NotifyRequest) { r.Customer = "" },
		"no question": func(r *notifierv1.NotifyRequest) { r.Question = "" },
	} {
		r := good()
		change(r)
		_, err := n.Notify(ctx(t), r)
		refused(t, "a request with "+what, err, codes.InvalidArgument)
	}
}
