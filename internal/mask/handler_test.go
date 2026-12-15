package mask

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"testing"
)

// secretValuer logs as a group that holds a secret.
type secretValuer struct{ secret string }

func (v secretValuer) LogValue() slog.Value {
	return slog.GroupValue(slog.String("config", v.secret), slog.Int("retries", 3))
}

// secretStringer prints as its secret.
type secretStringer struct{ secret string }

func (s secretStringer) String() string { return "conn " + s.secret }

// logEverywhere logs text through logger in every place a record can carry
// it: the message, attributes, groups, a LogValuer, an error, a Stringer, a
// byte slice, a struct and attributes and groups set on the logger.
func logEverywhere(logger *slog.Logger, text string) {
	err := fmt.Errorf("connect: %w", errors.New("dial "+text))
	logger.Info("saw " + text)
	logger.Info("attr", "value", text, slog.String("kv", text))
	logger.Error("error", "err", err)
	logger.Info("group", slog.Group("request", slog.String("header", text),
		slog.Group("inner", slog.Any("err", err))))
	logger.Info("valuer", "cfg", secretValuer{secret: text})
	logger.Info("stringer", "conn", secretStringer{secret: text})
	logger.Info("bytes", "body", []byte(text))
	logger.Info("struct", "v", struct{ Env []string }{Env: []string{"X=1", text}})
	logger.With("with", text).WithGroup("g").With("inner", text).Info("with", "late", text)
	logger.Info("key", text, 1)
}

func TestHandlerMasksEveryLoggedCorpusKey(t *testing.T) {
	corpus := loadCorpus(t)
	handlers := map[string]func(*bytes.Buffer) slog.Handler{
		"text": func(b *bytes.Buffer) slog.Handler { return slog.NewTextHandler(b, nil) },
		"json": func(b *bytes.Buffer) slog.Handler { return slog.NewJSONHandler(b, nil) },
	}
	for name, newNext := range handlers {
		t.Run(name, func(t *testing.T) {
			var buf bytes.Buffer
			logger := slog.New(NewHandler(newNext(&buf)))
			for _, s := range corpus {
				logEverywhere(logger, s.text)
			}
			out := buf.String()
			if !strings.Contains(out, "[masked:") || (!strings.Contains(out, "retries=3") &&
				!strings.Contains(out, `"retries":3`)) {
				t.Fatalf("the log does not look as expected:\n%s", out)
			}
			for _, s := range corpus {
				for _, needle := range []string{s.needle, escaped(s.needle)} {
					if strings.Contains(out, needle) {
						t.Errorf("a %s secret %q reached the log", s.kind, needle)
					}
				}
			}
		})
	}
}

// escaped is s as the text and JSON handlers write a newline.
func escaped(s string) string { return strings.ReplaceAll(s, "\n", `\n`) }

func TestHandlerKeepsRecords(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(NewHandler(slog.NewJSONHandler(&buf, nil)))
	logger.WithGroup("lease").With("id", "l-1").Info("granted", "runner", 3, "ok", true)
	got := strings.TrimSpace(buf.String())
	want := `"msg":"granted","lease":{"id":"l-1","runner":3,"ok":true}}`
	if !strings.HasSuffix(got, want) {
		t.Errorf("the record changed on the way through:\n got %s\nwant suffix %s", got, want)
	}
}

func TestHandlerEnabledFollowsNext(t *testing.T) {
	next := slog.NewTextHandler(&bytes.Buffer{}, &slog.HandlerOptions{Level: slog.LevelWarn})
	h := NewHandler(next)
	ctx := context.Background()
	if h.Enabled(ctx, slog.LevelInfo) || !h.Enabled(ctx, slog.LevelError) {
		t.Error("Enabled does not follow the next handler's level")
	}
}
