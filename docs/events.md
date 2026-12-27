# The event stream

Outside tools can follow what happens in the broker: agents registering,
sending heartbeats and going stale, blockers raised, answers recorded, and
leases moving from requested to released. The broker sends each event as a
[CloudEvent](https://github.com/cloudevents/spec/blob/v1.0.2/cloudevents/spec.md)
over [server-sent events](https://html.spec.whatwg.org/multipage/server-sent-events.html).

```
GET /events/v1?kind=blocker&kind=answer&customer=acme
Authorization: Bearer <ID token>
Accept: text/event-stream
```

## Where it is served

- **Cluster mode:** on the HTTPS listener, beside the pages. Send the
  same bearer ID token the admin API takes. The browser's sign-in cookie is
  not accepted.
- **Local mode:** on the MCP socket (`MCPSocketPath`), to the user who runs
  the broker, at `http://localhost/events/v1`. The local customer is
  `local`. A local broker with no MCP socket serves no stream.

Every role can follow the stream: viewer, operator, auditor and admin.

## What to ask for

| Parameter  | Meaning                                                                                        |
|------------|------------------------------------------------------------------------------------------------|
| `kind`     | `agent`, `blocker`, `answer` or `lease`. Repeat it for more than one kind. With none, you get every kind. |
| `customer` | A customer to follow. Repeat it for more than one customer, up to 32. With none, you get every customer you may see. |
| `after`    | A cursor to start after, as the stream's ids give it. With none, the stream starts at the end of each log and sends only new events. |

Each kind is a family of CloudEvent types:

| Kind      | Types                          |
|-----------|--------------------------------|
| `agent`   | `dev.dispatchyard.agent.*`     |
| `blocker` | `dev.dispatchyard.blocker.*`   |
| `answer`  | `dev.dispatchyard.answer.*`    |
| `lease`   | `dev.dispatchyard.lease.*`     |

A blocker has one answer at a time. When a person overrules it on the board,
the new answer is an event of type `dev.dispatchyard.answer.reversed`, and
`wait_for_answer` returns the new answer from then on. An agent that has acted
on the old one hears of it by following the `answer` kind.

A lease's events carry its id and how it moved: who asked for it and the
kind and urgency of its step, why it waits, the machine or model account
granted and when the grant lapses, and why it was taken back or released.
They never carry the step's repository or command, nor what the step
used. Agents follow their own leases the same way, through the MCP
`subscribe` tool's `lease` kind.

If you name a customer you may not see, the whole request is refused
with 403. The broker does not drop that customer and serve the others.

## Messages

The stream's first message has only an id: the cursor where the stream
starts. Each event then comes as one message. Its `id` is the cursor just
after that event, and its `data` is one CloudEvent in structured JSON:

```
id: acme:7,globex:3
data: {"specversion":"1.0","id":"evt_…","source":"/blocker","type":"dev.dispatchyard.blocker.raised","subject":"blk_…","time":"2026-12-18T09:00:03Z","datacontenttype":"application/json","data":{"blocker_id":"blk_…","session_id":"ses_1","agent":"build-bot","level":"C"},"dycustomer":"acme","dyseq":"7"}
```

Two extension attributes say where an event sits: `dycustomer` is its
customer, and `dyseq` is its position in that customer's log, a decimal
string. `data` holds only the fields listed for that type. A blocker's
question, options, evidence and other sealed content are never sent. An
event of a type the broker does not describe has no `data`.

Every 15 seconds the broker sends a `: heartbeat` comment, so proxies
keep the connection open.

A stream ends after 15 minutes, or when your sign-in ends if that is sooner:
your ID token's `exp`, or your session on the board. Open it again after the
last id you received, as the next section says. The broker checks your sign-in
and your roles each time.

## Picking up where you left off

The cursor names a position for every customer the stream follows, such
as `acme:7,globex:3`. When you reconnect, send the last id you received as
`Last-Event-ID`; most EventSource clients do this for you. You then get
every event you missed, once each. `Last-Event-ID` takes precedence over
`after`. A customer you follow that the cursor does not name starts from
the beginning of its log.

## Errors

| Status | Why                                                                                              |
|--------|--------------------------------------------------------------------------------------------------|
| 400    | An unknown parameter or kind, a bad cursor, a cursor naming a customer the stream does not follow, or a position past the end of a log. |
| 401    | No sign-in, or one that has ended.                                                                |
| 403    | A role that may not follow the stream, or a customer you may not see.                            |
| 429    | You already have 4 streams open, counting the board's live pages open in your browser.           |
| 503    | This broker has no event log.                                                                    |

## The board's live pages

The board keeps its pages up to date from the same events, through its
own route, `/board/live`: a new blocker shows in the list, an answered or
expired one leaves it, and the agents page and the timeline gain rows,
without a reload, and a page that loses its connection catches up once it
is back. A page left open does not keep you signed in: once your session ends,
the page says that it is no longer kept up to date. That route sends the page's own HTML to signed-in browsers and
is not an API: tools follow `/events/v1`. Each open live page is one of
your streams.
