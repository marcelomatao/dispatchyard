//go:build e2e

package e2e

import (
	"bufio"
	"context"
	"html"
	"net/http"
	"regexp"
	"strings"
	"testing"
	"time"
)

// TestE2ELiveRouteResumesAfterACut follows the board's live route of the
// built binary as a browser's EventSource does, over plain HTTP, so it
// runs without Chrome. A person who signed in through Dex opens acme's
// list and the stream its page names; a new blocker arrives as the list
// rendered again. The network is cut, the stream ends, the agent raises
// two more; once it is back, the stream opened again with Last-Event-ID
// brings the list with each of the three once.
func TestE2ELiveRouteResumesAfterACut(t *testing.T) {
	lc := startLiveCluster(t)
	b := (&signInCluster{base: lc.base, ca: lc.ca}).browser(t)
	code, page := b.get(t, lc.base+"/board/blockers?customer=acme")
	m := regexp.MustCompile(`<main data-live-url="([^"]+)">`).FindStringSubmatch(page)
	if code != http.StatusOK || m == nil {
		t.Fatalf("acme's list = %d, want 200 naming its live route:\n%s", code, page)
	}
	live := lc.base + html.UnescapeString(m[1])

	st := openLive(t, b.client, live, "")
	after := st.next(t)
	if after.data != "" || !strings.HasPrefix(after.id, "acme:") {
		t.Fatalf("first message %+v, want where the page read the log", after)
	}
	first := lc.raise(t, "Rerun the <i>flaky</i> test?")
	got := st.next(t)
	if n := strings.Count(got.data, `id="blocker-`+first+`"`); n != 1 || strings.Contains(got.data, "<i>") {
		t.Fatalf("the list after a raise holds the blocker %d times, escaped %v:\n%s",
			n, !strings.Contains(got.data, "<i>"), got.data)
	}
	last := got.id

	lc.network.cut(t)
	st.waitEnd(t)
	missed := []string{lc.raise(t, "Roll back the canary?"), lc.raise(t, "Tag the release?")}
	lc.network.restore()

	st = openLive(t, b.client, live, last)
	if m := st.next(t); m.id != last || m.data != "" {
		t.Fatalf("first message on resume %+v, want the id it resumed from", m)
	}
	got = st.next(t)
	for !strings.Contains(got.data, missed[1]) {
		got = st.next(t)
	}
	for _, id := range append([]string{first}, missed...) {
		if n := strings.Count(got.data, `id="blocker-`+id+`"`); n != 1 {
			t.Errorf("the list after resuming holds blocker %s %d times, want once", id, n)
		}
	}
}

// liveMessage is one server-sent message: its id and its data.
type liveMessage struct {
	id, data string
}

// liveReader reads a live stream.
type liveReader struct {
	msgs <-chan liveMessage
}

// openLive GETs the live route at url with client, sending lastID as
// Last-Event-ID when set, and reads its messages until the stream ends or
// the test does. The broker writes each line ended by LF.
func openLive(t *testing.T, client *http.Client, url, lastID string) *liveReader {
	t.Helper()
	ctx, cancel := context.WithCancel(t.Context())
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Accept", "text/event-stream")
	if lastID != "" {
		req.Header.Set("Last-Event-ID", lastID)
	}
	resp, err := client.Do(req) //nolint:bodyclose // closed in the cleanup, once the reader stops
	if err != nil {
		t.Fatal(err)
	}
	if resp.StatusCode != http.StatusOK || resp.Header.Get("Content-Type") != "text/event-stream" {
		t.Fatalf("GET %s = %d %q, want a stream", url, resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	msgs := make(chan liveMessage)
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer close(msgs)
		sc := bufio.NewScanner(resp.Body)
		sc.Buffer(nil, 1<<20)
		var m liveMessage
		var data []string
		for sc.Scan() {
			line := sc.Text()
			switch {
			case line == "":
				if m.id != "" || data != nil {
					m.data = strings.Join(data, "\n")
					select {
					case msgs <- m:
					case <-ctx.Done():
						return
					}
				}
				m, data = liveMessage{}, nil
			case strings.HasPrefix(line, "id: "):
				m.id = line[len("id: "):]
			case strings.HasPrefix(line, "data: "):
				data = append(data, line[len("data: "):])
			}
		}
	}()
	t.Cleanup(func() {
		cancel()
		_ = resp.Body.Close()
		<-done
	})
	return &liveReader{msgs: msgs}
}

// next returns the next message, failing the test when the stream ends or
// is quiet for long.
func (r *liveReader) next(t *testing.T) liveMessage {
	t.Helper()
	select {
	case m, ok := <-r.msgs:
		if !ok {
			t.Fatal("the stream ended")
		}
		return m
	case <-time.After(stepTimeout):
		t.Fatal("no message")
	}
	return liveMessage{}
}

// waitEnd waits for the stream to end, failing the test when it does not.
func (r *liveReader) waitEnd(t *testing.T) {
	t.Helper()
	for {
		select {
		case m, ok := <-r.msgs:
			if !ok {
				return
			}
			t.Logf("a message as the stream ends: %+v", m)
		case <-time.After(stepTimeout):
			t.Fatal("the stream goes on: the network was not cut")
		}
	}
}
