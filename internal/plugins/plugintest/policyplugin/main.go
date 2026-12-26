// Command policyplugin is a policy plugin for tests, with a language small
// enough to read at once: a JSON list of who may have which answer.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/signal"
	"slices"
	"syscall"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/health"
	healthpb "google.golang.org/grpc/health/grpc_health_v1"
	"google.golang.org/grpc/status"

	policyv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/policy/v1"
	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
	"github.com/marcelomatao/dispatchyard/internal/plugins"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := serve(ctx, os.Getenv(plugins.EnvSocket)); err != nil {
		fmt.Fprintln(os.Stderr, "policyplugin:", err)
		os.Exit(1)
	}
}

func serve(ctx context.Context, path string) error {
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return err
	}
	s := grpc.NewServer(plugins.ServerOptions()...)
	healthpb.RegisterHealthServer(s, health.NewServer())
	pluginv1.RegisterPluginServer(s, plugin{})
	policyv1.RegisterPolicyServer(s, plugin{})
	stop := context.AfterFunc(ctx, s.Stop)
	defer stop()
	return s.Serve(ln)
}

type plugin struct {
	pluginv1.UnimplementedPluginServer
	policyv1.UnimplementedPolicyServer
}

func (plugin) Describe(context.Context, *pluginv1.DescribeRequest) (*pluginv1.DescribeResponse, error) {
	return &pluginv1.DescribeResponse{Name: "toy", Kind: "policy", Version: "0.1.0"}, nil
}

func (plugin) Configure(context.Context, *pluginv1.ConfigureRequest) (*pluginv1.ConfigureResponse, error) {
	return &pluginv1.ConfigureResponse{}, nil
}

// line allows Option, "*" being every one, for the blockers of Agent and
// Kind, each "" being any.
type line struct{ Agent, Kind, Option string }

func parse(text string) ([]line, error) {
	var ls []line
	if err := json.Unmarshal([]byte(text), &ls); err != nil {
		return nil, err
	}
	if len(ls) == 0 {
		return nil, errors.New("the policy allows nothing")
	}
	return ls, nil
}

func (plugin) Check(_ context.Context, r *policyv1.CheckRequest) (*policyv1.CheckResponse, error) {
	if _, err := parse(r.GetPolicy()); err != nil {
		return &policyv1.CheckResponse{Problem: err.Error()}, nil
	}
	return &policyv1.CheckResponse{}, nil
}

func (plugin) Decide(_ context.Context, r *policyv1.DecideRequest) (*policyv1.DecideResponse, error) {
	b := r.GetBlocker()
	ls, err := parse(r.GetPolicy())
	if err != nil {
		return nil, status.Error(codes.InvalidArgument, err.Error())
	}
	if len(b.GetOptions()) == 0 {
		return nil, status.Error(codes.InvalidArgument, "the blocker has no options")
	}
	var chosen []string
	for _, o := range b.GetOptions() {
		if slices.ContainsFunc(ls, func(l line) bool {
			return (l.Agent == "" || l.Agent == b.GetAgent()) && (l.Kind == "" || l.Kind == b.GetKind()) && (l.Option == "*" || l.Option == o)
		}) {
			chosen = append(chosen, o)
		}
	}
	if len(chosen) != 1 {
		return &policyv1.DecideResponse{}, nil
	}
	return &policyv1.DecideResponse{Option: chosen[0]}, nil
}
