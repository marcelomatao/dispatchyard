package slack

import (
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	notifierv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/notifier/v1"
)

func TestParseChannels(t *testing.T) {
	for v, want := range map[string]channels{
		"C0123ABCD":                              {"": "C0123ABCD"},
		"acme=C0123ABCD":                         {"acme": "C0123ABCD"},
		" acme = C0123ABCD, globex=G0456EFGH ":   {"acme": "C0123ABCD", "globex": "G0456EFGH"},
		"acme=C0123ABCD,C0789JKLM,globex=C0AAAA": {"acme": "C0123ABCD", "": "C0789JKLM", "globex": "C0AAAA"},
	} {
		if got, err := parseChannels(v); err != nil || !maps.Equal(got, want) {
			t.Errorf("parseChannels(%q) = %v, %v, want %v", v, got, err, want)
		}
	}
	for _, v := range []string{"", "acme=", "=C0123ABCD", "acme=#ops", "acme=C0123ABCD,", "acme=C0123ABCD,acme=C0456EFGH",
		"C0123ABCD,C0456EFGH", "acme=C0123ABCD=C0456EFGH"} {
		if got, err := parseChannels(v); err == nil {
			t.Errorf("parseChannels(%q) = %v, want an error", v, got)
		}
	}
	for _, c := range []string{"*", "Acme", "acme globex"} {
		if _, err := parseChannels("acme=C0123ABCD, " + c + "=C0456EFGH"); err == nil || !strings.Contains(err.Error(), strconv.Quote(c)) {
			t.Errorf("customer %q: %v, want an error that names it", c, err)
		}
	}
}

// Each customer's blocker is posted to its own channel, and one with none
// is posted nowhere.
func TestACustomersBlockerGoesToItsOwnChannel(t *testing.T) {
	var got []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var post struct {
			Channel string `json:"channel"`
		}
		if err := json.NewDecoder(r.Body).Decode(&post); err != nil {
			t.Error(err)
		}
		got = append(got, post.Channel)
		_, _ = io.WriteString(w, `{"ok": true}`)
	}))
	defer srv.Close()
	cfg, err := configure(map[string]string{"api": srv.URL, "token": "xoxb-1", "channel": "acme=C0ACME, globex=C0GLOBEX"})
	if err != nil {
		t.Fatal(err)
	}
	n := &Notifier{cfg: cfg}
	for customer, want := range map[string]string{"acme": "C0ACME", "globex": "C0GLOBEX", "initech": ""} {
		got = nil
		_, err := n.Notify(t.Context(), &notifierv1.NotifyRequest{BlockerId: "b", Customer: customer, Level: "D", Question: "Ship?"})
		switch {
		case want != "" && (err != nil || len(got) != 1 || got[0] != want):
			t.Errorf("%s: posted to %v, %v, want %s", customer, got, err, want)
		case want == "" && (status.Code(err) != codes.FailedPrecondition || len(got) != 0):
			t.Errorf("%s, with no channel: posted to %v, %v, want a refusal and no post", customer, got, err)
		}
	}
}
