# Blockers in Slack

`dispatchyard-slack` is the notifier plugin for Slack. When an agent raises a
blocker that only a person may answer, level D, the broker posts it to its
customer's Slack channel: its level, its question, its deadline and a link to it on the
board. The blocker's evidence is never posted. The question is an agent's
text, so it is posted as plain text that can mention no one and make no
link, cut at 1,000 characters.

## Set up Slack

Make a Slack app with a bot that has the `chat:write` scope, install it in
your workspace and invite it to the channel. Keep its bot token in a file
readable by the broker's user only.

## Approve the plugin

Approve it in the plugins file (see [Plugins](plugins.md)):

```json
{
  "name": "slack",
  "publisher": "dispatchyard",
  "program": "/usr/lib/dispatchyard/plugins/dispatchyard-slack",
  "grants": {
    "token": "/etc/dispatchyard/slack-token",
    "channel": "C0123ABCD",
    "api": "https://slack.com/api",
    "server": "slack.com:443"
  }
}
```

The channel is the channel's id, which Slack shows in the channel's
details, not its name. A broker with more than one customer gives each its
own: `"channel": "acme=C0123ABCD, globex=C0456EFGH"`. An id alone among them
is the channel of every customer not named; with none, their blockers show on
the board and are posted nowhere, and the broker's log says so. The server is the API's host and port: the plugin's
sandbox lets it connect to that port only. Then name the plugin in the broker's settings:

```json
{
  "plugins_file": "/etc/dispatchyard/plugins.json",
  "notifier_plugin": "slack"
}
```

The link to the board needs `public_url`, which cluster mode has; local mode
posts without one.

Each post is sent on its own, so raising a blocker never waits for Slack. If
Slack refuses a post or does not answer within 15 seconds, the broker's log
says so by the blocker's id. The board still shows the blocker.
