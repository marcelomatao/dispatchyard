package server

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net"
	"net/http"

	"github.com/marcelomatao/dispatchyard/internal/observe"
	httptransport "github.com/marcelomatao/dispatchyard/internal/transport/http"
)

// clusterMetrics is what a cluster's broker counts, and the page that shows
// it. Without a page nothing is counted.
type clusterMetrics struct {
	requests    *observe.Requests
	checkpoints *observe.Checkpoints
	leading     func(bool)
	stop        func()
}

// startClusterMetrics serves the metrics page on listen, or counts nothing
// when that is empty. The requests are counted and timed, not logged: the
// probes and the board's streams would fill the log.
func startClusterMetrics(ctx context.Context, listen string, log *slog.Logger) (clusterMetrics, error) {
	m := clusterMetrics{leading: func(bool) {}, stop: func() {}}
	if listen == "" {
		return m, nil
	}
	reg := observe.NewRegistry()
	var err error
	if m.requests, err = observe.NewRequests(observe.Options{Registerer: reg}); err != nil {
		return m, err
	}
	if m.checkpoints, err = observe.NewCheckpoints(reg); err != nil {
		return m, err
	}
	if m.leading, err = observe.NewLeading(reg); err != nil {
		return m, err
	}
	var lc net.ListenConfig
	lis, err := lc.Listen(ctx, "tcp", listen)
	if err != nil {
		return m, fmt.Errorf("server: listen for metrics: %w", err)
	}
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", observe.MetricsHandler(reg))
	srv := httptransport.NewServer(mux)
	srv.ErrorLog = slog.NewLogLogger(log.Handler(), slog.LevelWarn)
	done := make(chan struct{})
	go func() {
		defer close(done)
		if err := srv.Serve(lis); !errors.Is(err, http.ErrServerClosed) {
			log.ErrorContext(ctx, "serve the metrics page", "err", err)
		}
	}()
	log.InfoContext(ctx, "serving metrics", "metrics_addr", lis.Addr().String())
	m.stop = func() {
		_ = srv.Close() // a scrape under way is worth no wait
		<-done
	}
	return m, nil
}
