// Package slack is the notifier plugin for Slack: it posts each blocker
// that needs a person to its customer's channel, with its question and a
// link to it on the board, and never its evidence.
package slack

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	notifierv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/notifier/v1"
	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
)

// The plugin's name, kind and version, as its manifest gives them.
const (
	Name    = "slack"
	Kind    = "notifier"
	Version = "0.1.0"
)

// maxQuestion bounds how much of a question is posted.
const maxQuestion = 1000

var channelPattern = regexp.MustCompile(`^[CG][A-Z0-9]{4,20}$`)

// Notifier serves the Plugin and Notifier services for Slack.
type Notifier struct {
	pluginv1.UnimplementedPluginServer
	notifierv1.UnimplementedNotifierServer

	mu  sync.Mutex
	cfg *config
}

type config struct {
	api      *url.URL
	token    string
	channels channels
	http     *http.Client
}

// New returns a notifier that posts once it is configured.
func New() *Notifier { return &Notifier{} }

// Describe says which plugin this is.
func (*Notifier) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{Name: Name, Kind: Kind, Version: Version}, nil
}

// Configure takes the grants: token, a bot token that may post to channel,
// a channel's id or each customer's (see parseChannels), and api, Slack's
// Web API, https://slack.com/api.
func (n *Notifier) Configure(_ context.Context, r *pluginv1.ConfigureRequest) (*pluginv1.ConfigureResponse, error) {
	g := map[string]string{}
	for _, gr := range r.GetGrants() {
		g[gr.GetNeed()] = gr.GetValue()
	}
	cfg, err := configure(g)
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	n.mu.Lock()
	n.cfg = cfg
	n.mu.Unlock()
	return &pluginv1.ConfigureResponse{}, nil
}

func configure(g map[string]string) (*config, error) {
	u, err := url.Parse(g["api"])
	if err != nil || u.Host == "" || u.RawQuery != "" || u.User != nil {
		return nil, errors.New("slack: api is not a URL such as https://slack.com/api")
	}
	if u.Scheme != "https" && (u.Scheme != "http" || !loopback(u.Hostname())) {
		return nil, errors.New("slack: api is not https, or http on a loopback address")
	}
	if g["token"] == "" {
		return nil, errors.New("slack: the token is empty")
	}
	to, err := parseChannels(g["channel"])
	if err != nil {
		return nil, err
	}
	return &config{api: u, token: g["token"], channels: to, http: &http.Client{
		Timeout:   15 * time.Second,
		Transport: &http.Transport{Proxy: nil},
		// A redirect could carry the token elsewhere.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}}, nil
}

func loopback(host string) bool {
	ip := net.ParseIP(host)
	return host == "localhost" || ip != nil && ip.IsLoopback()
}

// Notify posts the blocker to its customer's channel.
func (n *Notifier) Notify(ctx context.Context, r *notifierv1.NotifyRequest) (*notifierv1.NotifyResponse, error) {
	n.mu.Lock()
	cfg := n.cfg
	n.mu.Unlock()
	if cfg == nil {
		return nil, status.Error(codes.FailedPrecondition, "slack: not configured")
	}
	if r.GetBlockerId() == "" || r.GetCustomer() == "" || r.GetQuestion() == "" {
		return nil, status.Error(codes.InvalidArgument, "slack: a blocker to tell of names its id, its customer and its question")
	}
	channel, ok := cfg.channels.of(r.GetCustomer())
	if !ok {
		return nil, status.Error(codes.FailedPrecondition, "slack: the grant channel names no channel for this blocker's customer")
	}
	body, err := json.Marshal(map[string]any{
		"channel": channel, "text": message(r),
		"unfurl_links": false, "unfurl_media": false,
	})
	if err != nil {
		return nil, err
	}
	u := cfg.api.JoinPath("chat.postMessage")
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, u.String(), bytes.NewReader(body)) //nolint:gosec // the API an admin granted
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+cfg.token)
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := cfg.http.Do(req) //nolint:gosec // the API an admin granted
	if err != nil {
		return nil, status.Errorf(codes.Unavailable, "slack: %v", err)
	}
	defer func() { _ = resp.Body.Close() }()
	var out struct {
		OK    bool   `json:"ok"`
		Error string `json:"error"`
	}
	b, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<16))
	if resp.StatusCode != http.StatusOK || json.Unmarshal(b, &out) != nil || !out.OK {
		// Slack's errors are codes such as channel_not_found.
		return nil, status.Errorf(codes.Unavailable, "slack: chat.postMessage: %d %s", resp.StatusCode, out.Error)
	}
	return &notifierv1.NotifyResponse{}, nil
}

// message is the post: the question, as text to show, with Slack's
// control characters escaped so that it can neither mention anyone nor
// make a link, then the deadline and the link to the board.
func message(r *notifierv1.NotifyRequest) string {
	q := r.GetQuestion()
	if len([]rune(q)) > maxQuestion {
		q = string([]rune(q)[:maxQuestion]) + "…"
	}
	var b strings.Builder
	fmt.Fprintf(&b, "A blocker needs a person (level %s): %s", escape(r.GetLevel()), escape(q))
	if r.GetDeadline() != nil {
		fmt.Fprintf(&b, "\nNeeded by %s.", r.GetDeadline().AsTime().UTC().Format("2006-01-02 15:04 UTC"))
	}
	if link := r.GetLink(); strings.HasPrefix(link, "https://") || strings.HasPrefix(link, "http://") {
		fmt.Fprintf(&b, "\n<%s|Open it on the board>", strings.NewReplacer("|", "%7C", ">", "%3E", "<", "%3C").Replace(link))
	}
	return b.String()
}

// escape escapes the three characters Slack's text format reads as
// markup: <@U1> mentions someone, <!channel> everyone, <url|x> links.
func escape(s string) string {
	return strings.NewReplacer("&", "&amp;", "<", "&lt;", ">", "&gt;").Replace(s)
}
