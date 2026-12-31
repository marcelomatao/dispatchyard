package httptransport

import (
	"context"
	"errors"
	"net/http"
	"strconv"

	"github.com/grpc-ecosystem/grpc-gateway/v2/runtime"
	"go.opentelemetry.io/otel/propagation"

	"github.com/marcelomatao/dispatchyard/internal/observe"
)

// transport names the JSON gateway in request metrics, spans and logs.
const transport = "http"

// propagator reads a caller's trace context from W3C traceparent and
// tracestate headers.
var propagator = propagation.TraceContext{}

// unmatched names a request that no gateway route matched.
const unmatched = "unmatched"

// routeKey is the context key for the *route a request matched.
type routeKey struct{}

// route is where routeMiddleware leaves the route a request matched, for
// observeHandler to read once the gateway has answered.
type route struct {
	name string
}

// observeHandler records each request to next with r: a span that joins any
// trace the caller sent, a log line and a count. They are named by the
// gateway route the request matched, such as "GET /v1/health", or by its
// method and "unmatched", never by its raw path, which can hold anything.
// Request and response bodies are never recorded.
func observeHandler(r *observe.Requests, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		matched := &route{}
		ctx := propagator.Extract(req.Context(), propagation.HeaderCarrier(req.Header))
		ctx = context.WithValue(ctx, routeKey{}, matched)
		ctx, rec := r.Start(ctx, transport, knownMethod(req.Method))
		sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		next.ServeHTTP(sw, req.WithContext(ctx))

		name := matched.name
		if name == "" {
			name = knownMethod(req.Method) + " " + unmatched
		}
		var err error
		if sw.code >= http.StatusInternalServerError {
			err = errors.New(http.StatusText(sw.code))
		}
		rec.End(ctx, name, strconv.Itoa(sw.code), err)
	})
}

// Observed counts and times the requests to mux with r, named by their method
// and the pattern of mux that they matched. A stream counts once it ends.
func Observed(r *observe.Requests, mux *http.ServeMux) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		_, pattern := mux.Handler(req)
		if pattern == "" {
			pattern = unmatched
		}
		name := knownMethod(req.Method) + " " + pattern
		ctx, rec := r.Start(propagator.Extract(req.Context(), propagation.HeaderCarrier(req.Header)), transport, name)
		sw := &statusWriter{ResponseWriter: w, code: http.StatusOK}
		mux.ServeHTTP(sw, req.WithContext(ctx))
		var err error
		if sw.code >= http.StatusInternalServerError {
			err = errors.New(http.StatusText(sw.code))
		}
		rec.End(ctx, name, strconv.Itoa(sw.code), err)
	})
}

// routeMiddleware runs inside the gateway once a route has matched, and
// leaves the route's method and path pattern for observeHandler.
func routeMiddleware(next runtime.HandlerFunc) runtime.HandlerFunc {
	return func(w http.ResponseWriter, req *http.Request, params map[string]string) {
		matched, ok := req.Context().Value(routeKey{}).(*route)
		if pattern, found := runtime.HTTPPattern(req.Context()); ok && found {
			matched.name = knownMethod(req.Method) + " " + pattern.String()
		}
		next(w, req, params)
	}
}

// knownMethod returns m when it is a standard HTTP method and "OTHER"
// otherwise, so a caller cannot add metric labels at will.
func knownMethod(m string) string {
	switch m {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch,
		http.MethodDelete, http.MethodOptions, http.MethodConnect, http.MethodTrace:
		return m
	}
	return "OTHER"
}

// statusWriter remembers the status code written through it.
type statusWriter struct {
	http.ResponseWriter
	code    int
	written bool
}

// WriteHeader records code and passes it on.
func (w *statusWriter) WriteHeader(code int) {
	if !w.written {
		w.code, w.written = code, true
	}
	w.ResponseWriter.WriteHeader(code)
}

// Write passes b on; a write before WriteHeader means 200.
func (w *statusWriter) Write(b []byte) (int, error) {
	w.written = true
	return w.ResponseWriter.Write(b)
}

// Flush flushes the response when the writer below can, which the gateway
// needs for streamed responses.
func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Unwrap returns the writer below, for http.ResponseController.
func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }
