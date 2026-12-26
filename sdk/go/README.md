# Go SDK

The Go SDK agents use to talk to a broker over MCP. It checks the signature and level of every answer before handing it to the agent.

```go
import (
	dispatchyard "github.com/marcelomatao/dispatchyard/sdk/go"
	"github.com/marcelomatao/dispatchyard/sdk/go/verify"
)

key, err := verify.ParseKey(keyID, publicKeyBase64) // pinned in the agent's configuration
c, err := dispatchyard.Connect(ctx, dispatchyard.Options{
	Endpoint:    dispatchyard.Socket(socketPath), // or Stdio("dispatchyard", "mcp"), HTTPS(url, tokens, nil)
	TrustedKeys: []verify.Key{key},
})
s, err := c.Register(ctx, dispatchyard.RegisterInput{Label: "deploy bot"})
b, err := c.RaiseBlocker(ctx, dispatchyard.RaiseBlockerInput{SessionID: s.ID /* ... */})
answer, err := c.WaitForAnswer(ctx, b) // only an answer that passes every check
```

- **Keys.** The SDK never fetches the broker's keys: the agent pins them. An answer signed by any other key is refused.
- **Checks.** `WaitForAnswer` checks each answer with package `verify`, a second implementation of [SPEC.md](../../internal/blocker/answer/SPEC.md) that imports nothing of the broker's: the signature, that it answers this blocker, that the broker's copy of the blocker is what the agent raised (apart from secrets the broker masks), the expiry, and who may answer the blocker's level. A refusal is a `*verify.Error` whose `Reason` names the check, and the answer is not returned.
- **Reconnecting.** After a dropped connection the client reconnects with backoff. `Heartbeat` and `WaitForAnswer` are asked again; `Register`, `RaiseBlocker` and `Answer` return `ErrConnectionLost`, since the broker may have acted on them. `Subscribe` resumes after the last event it delivered.
- **Leases.** `WithLease` asks for a lease before a heavy step, runs the step while the lease is granted, and always releases it: when the step returns, fails or panics, and even after the step's context ends. A queued lease is given up at once and returns a `*QueuedError`, without running the step, unless `Wait` gives it time: `WithLease` then hears of the grant through `Subscribe` and runs the step once the lease is granted. When the wait ends first, or the lease's owner releases it meanwhile, the step does not run and the error is a `*QueuedError`. Waiting needs a broker whose `subscribe` has the `lease` kind (version 2); with an older one, a queued lease is given up at once. `RequestLease` and `Release` are the plain calls; neither is asked again after a dropped connection. With `Dir` set to the step's working copy, the release also carries the size of the change made by the commits under the lease, read from git: commits, lines added and removed, and files touched. A count git cannot give, such as the lines of a binary file, is left out rather than sent as zero, and a history rewritten under the lease sends no change at all. The lease carries its `StartToken`, which a step on a node agent's machine needs: run the step with `dispatchyard exec`, with the token in `DISPATCHYARD_START_TOKEN` (`StartTokenEnv`). `RequestLease` asks for output version 3, so it needs a broker that has it. A `model_call` may carry its `TaskClass`, `Level` and `CanWait`, and `Release` how the step went, in `Outcome`; both need a broker with version 4 of those tools.

  ```go
  err := c.WithLease(ctx, dispatchyard.RequestLeaseInput{SessionID: s.ID, Kind: "test", Repo: "app", Command: "make check"},
  	func(ctx context.Context, l dispatchyard.Lease) error { return runTests(ctx) })
  ```
- **Events.** Subscribed events are the broker's word and are not signed; act on an answer only through `WaitForAnswer`.
- **Tests.** `go test ./sdk/go/...` runs every case of the shared client fixtures, answers and leases, in [testdata/clients](../../testdata/clients/README.md); `go test -tags=integration ./sdk/go/...` adds a real broker on its local socket.
