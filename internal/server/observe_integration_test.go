//go:build integration

package server

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"

	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"go.opentelemetry.io/otel/trace"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"

	adminv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/admin/v1"
	"github.com/marcelomatao/dispatchyard/internal/observe"
	grpctransport "github.com/marcelomatao/dispatchyard/internal/transport/grpc"
)

// syncBuffer is a bytes.Buffer that the server's goroutines and the test
// can share.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// lines returns the JSON log lines written so far.
func (b *syncBuffer) lines(t *testing.T) []map[string]any {
	t.Helper()
	var out []map[string]any
	for _, raw := range strings.Split(strings.TrimSpace(b.String()), "\n") {
		var line map[string]any
		if err := json.Unmarshal([]byte(raw), &line); err != nil {
			t.Fatalf("log line %q is not JSON: %v", raw, err)
		}
		out = append(out, line)
	}
	return out
}

// observedServer is a server started by startObservedServer.
type observedServer struct {
	addrs  Addrs
	admin  adminv1.AdminServiceClient
	log    *syncBuffer
	logger interface{ Info(string, ...any) }
}

// startObservedServer runs a server with a metrics page until the test
// ends. A nil tp leaves the server its default tracer provider.
func startObservedServer(t *testing.T, tp trace.TracerProvider) *observedServer {
	t.Helper()
	o := &observedServer{log: &syncBuffer{}}
	logger := observe.NewLogger(o.log, nil)
	o.logger = logger
	ctx, cancel := context.WithCancel(t.Context())
	ready := make(chan Addrs, 1)
	result := make(chan error, 1)
	go func() {
		result <- Run(ctx, Config{
			GRPCAddr:       "127.0.0.1:0",
			HTTPAddr:       "127.0.0.1:0",
			MetricsAddr:    "127.0.0.1:0",
			Version:        "v9.8.7",
			Authenticator:  grpctransport.AllowAllUntilSignIn{},
			Logger:         logger,
			TracerProvider: tp,
			Ready:          func(a Addrs) { ready <- a },
		})
	}()
	select {
	case o.addrs = <-ready:
	case err := <-result:
		t.Fatalf("Run returned before ready: %v", err)
	}
	t.Cleanup(func() {
		cancel()
		if err := <-result; err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	conn, err := grpc.NewClient(o.addrs.GRPC, grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	o.admin = adminv1.NewAdminServiceClient(conn)
	return o
}

// fetch GETs url with header and returns the status and body.
func fetch(t *testing.T, url string, header http.Header) (int, string) {
	t.Helper()
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, url, nil)
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header[k] = v
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, string(body)
}

// corpusLine is one fake secret from the mask package's test corpus.
type corpusLine struct {
	kind, text, needle string
}

// readCorpus reads internal/mask/testdata/corpus.txt.
func readCorpus(t *testing.T) []corpusLine {
	t.Helper()
	f, err := os.Open("../mask/testdata/corpus.txt")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var out []corpusLine
	scan := bufio.NewScanner(f)
	for scan.Scan() {
		line := scan.Text()
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		parts := strings.Split(line, "\t")
		if len(parts) != 3 {
			t.Fatalf("corpus line %q has %d fields, want 3", line, len(parts))
		}
		out = append(out, corpusLine{
			kind: parts[0], text: strings.ReplaceAll(parts[1], `\n`, "\n"), needle: parts[2],
		})
	}
	if err := scan.Err(); err != nil {
		t.Fatal(err)
	}
	if len(out) == 0 {
		t.Fatal("the corpus is empty")
	}
	return out
}

// Requests over gRPC and JSON show on the metrics page, each JSON request is
// one trace from the gateway into the gRPC call, and the log is masked.
func TestIntegrationObserve(t *testing.T) {
	spans := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(spans))
	t.Cleanup(func() { _ = tp.Shutdown(context.Background()) })
	o := startObservedServer(t, tp)
	corpus := readCorpus(t)
	secret := corpus[0]

	if _, err := o.admin.Health(t.Context(), &adminv1.HealthRequest{}); err != nil {
		t.Fatal(err)
	}
	if code, body := fetch(t, "http://"+o.addrs.HTTP+"/v1/version", nil); code != http.StatusOK {
		t.Fatalf("GET /v1/version = %d %s", code, body)
	}
	// A secret in the path, the query and a header goes nowhere.
	fetch(t, "http://"+o.addrs.HTTP+"/v1/"+secret.needle+"?key="+secret.needle,
		http.Header{"Authorization": {"Bearer " + secret.needle}})

	t.Run("metrics", func(t *testing.T) {
		code, page := fetch(t, "http://"+o.addrs.Metrics+"/metrics", nil)
		if code != http.StatusOK {
			t.Fatalf("GET /metrics = %d", code)
		}
		for _, want := range []string{
			`dispatchyard_requests_total{code="OK",method="/dispatchyard.admin.v1.AdminService/Health",transport="grpc"} 1`,
			`dispatchyard_requests_total{code="OK",method="/dispatchyard.admin.v1.AdminService/Version",transport="grpc"} 1`,
			`dispatchyard_requests_total{code="200",method="GET /v1/version",transport="http"} 1`,
			`dispatchyard_requests_total{code="404",method="GET unmatched",transport="http"} 1`,
			`dispatchyard_request_duration_seconds_count{code="200",method="GET /v1/version",transport="http"} 1`,
			"go_goroutines ",
		} {
			if !strings.Contains(page, want) {
				t.Errorf("the metrics page lacks %s", want)
			}
		}
		if strings.Contains(page, secret.needle) {
			t.Error("the metrics page holds the secret from the request")
		}
	})

	t.Run("traces", func(t *testing.T) {
		byName := map[string]tracetest.SpanStub{}
		for _, s := range spans.GetSpans() {
			byName[s.Name] = s
			for _, a := range s.Attributes {
				if strings.Contains(a.Value.AsString(), secret.needle) {
					t.Errorf("span %s attribute %s holds the secret", s.Name, a.Key)
				}
			}
			if strings.Contains(s.Name, secret.needle) {
				t.Errorf("span %q holds the secret", s.Name)
			}
		}
		gw, ok := byName["GET /v1/version"]
		if !ok {
			t.Fatalf("no gateway span among %v", byName)
		}
		call, ok := byName["/dispatchyard.admin.v1.AdminService/Version"]
		if !ok {
			t.Fatalf("no gRPC span among %v", byName)
		}
		if call.SpanContext.TraceID() != gw.SpanContext.TraceID() || call.Parent.SpanID() != gw.SpanContext.SpanID() {
			t.Errorf("gRPC span (trace %v, parent %v) is not the gateway span's (trace %v, span %v) child",
				call.SpanContext.TraceID(), call.Parent.SpanID(), gw.SpanContext.TraceID(), gw.SpanContext.SpanID())
		}
		if _, ok := byName["/dispatchyard.admin.v1.AdminService/Health"]; !ok {
			t.Errorf("no span for the gRPC Health call among %v", byName)
		}
	})

	t.Run("logs", func(t *testing.T) {
		for _, c := range corpus {
			o.logger.Info("calling out", "detail", c.text)
		}
		logged := o.log.String()
		for _, c := range corpus {
			if strings.Contains(logged, c.needle) {
				t.Errorf("the log holds the %s secret %q", c.kind, c.needle)
			}
		}
		var requests int
		for _, line := range o.log.lines(t) {
			if line["msg"] == "request" {
				requests++
				if line["trace_id"] == nil {
					t.Errorf("request log line has no trace id: %v", line)
				}
			}
		}
		if requests != 4 {
			t.Errorf("%d request log lines, want 4 (two gRPC calls, two JSON requests)", requests)
		}
	})
}

// With no tracer provider given, the server traces with no exporter, says
// so when it starts, and still puts trace ids in its log lines.
func TestIntegrationDefaultTracerHasNoExporter(t *testing.T) {
	o := startObservedServer(t, nil)
	if _, err := o.admin.Version(t.Context(), &adminv1.VersionRequest{}); err != nil {
		t.Fatal(err)
	}
	var said, traced bool
	for _, line := range o.log.lines(t) {
		if msg, _ := line["msg"].(string); strings.Contains(msg, "no trace exporter") {
			said = true
		}
		if line["msg"] == "request" && line["trace_id"] != nil {
			traced = true
		}
	}
	if !said {
		t.Errorf("the startup log does not say traces are not exported:\n%s", o.log)
	}
	if !traced {
		t.Errorf("no request log line with a trace id:\n%s", o.log)
	}
}
