package plugins

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"slices"

	"google.golang.org/grpc"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/mem"
	"google.golang.org/grpc/status"

	pluginv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/v1"
)

// Expose starts the plugin called name, as Start does, and serves it on a
// unix socket at path until ctx ends or the plugin does, which is an error.
// It is for a plugin that runs away from its broker, in a container of its
// own: the plugin's program, its secrets and its other grants are here, and
// the broker, which names the socket in its plugins file, sees none of them.
// Configure is refused on that socket, so the broker cannot change what the
// plugin was granted. The broker's group may connect, and no one else.
func (h *Host) Expose(ctx context.Context, name, path string) error {
	if slices.ContainsFunc(h.Approvals.Plugins, func(p Approval) bool { return p.Name == name && p.Socket != "" }) {
		return fmt.Errorf("%w: plugin %q names a socket: its plugins file is the broker's, not its own", ErrInvalid, name)
	}
	p, err := h.Start(ctx, name)
	if err != nil {
		return err
	}
	// The plugin is stopped once nothing is served; that it was slow to end
	// changes nothing here.
	defer func() { _ = p.Stop() }()
	// A socket left by a container that was killed.
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("plugins: %w", err)
	}
	var lc net.ListenConfig
	lis, err := lc.Listen(ctx, "unix", path)
	if err != nil {
		return fmt.Errorf("plugins: %w", err)
	}
	if err := os.Chmod(path, 0o660); err != nil { //nolint:gosec // the broker's group connects to it
		_ = lis.Close()
		return fmt.Errorf("plugins: %w", err)
	}
	srv := grpc.NewServer(grpc.ForceServerCodecV2(frames{}), grpc.UnknownServiceHandler(relay(p.Conn))) //nolint:contextcheck // each call has its own
	var served error
	done := make(chan struct{})
	go func() { defer close(done); served = srv.Serve(lis) }()
	select {
	case <-ctx.Done():
		srv.Stop()
		<-done
		return nil
	case <-p.Exited():
		srv.Stop()
		<-done
		return fmt.Errorf("plugins: plugin %q ended", name)
	case <-done:
		return fmt.Errorf("plugins: serve plugin %q: %w", name, served)
	}
}

// relay passes each call to the plugin at conn, both ways, message by
// message, but for Configure.
func relay(conn *grpc.ClientConn) grpc.StreamHandler {
	return func(_ any, in grpc.ServerStream) error {
		method, ok := grpc.MethodFromServerStream(in)
		if !ok || method == pluginv1.Plugin_Configure_FullMethodName {
			return status.Error(codes.PermissionDenied, "plugins: this plugin was given its grants where it runs")
		}
		ctx, cancel := context.WithCancel(in.Context())
		defer cancel()
		out, err := conn.NewStream(ctx, &grpc.StreamDesc{ServerStreams: true, ClientStreams: true}, method,
			grpc.ForceCodecV2(frames{}))
		if err != nil {
			return err
		}
		// It ends with the call: in's receive fails once the handler returns.
		go func() {
			for {
				var f frame
				err := in.RecvMsg(&f)
				if errors.Is(err, io.EOF) {
					_ = out.CloseSend()
					return
				}
				if err != nil || out.SendMsg(&f) != nil {
					cancel()
					return
				}
			}
		}()
		for {
			var f frame
			if err := out.RecvMsg(&f); errors.Is(err, io.EOF) {
				return nil
			} else if err != nil {
				return err
			}
			if err := in.SendMsg(&f); err != nil {
				return err
			}
		}
	}
}

// frame is a message as it is on the wire.
type frame struct{ b []byte }

// frames passes messages on without decoding them.
type frames struct{}

func (frames) Marshal(v any) (mem.BufferSlice, error) {
	f, ok := v.(*frame)
	if !ok {
		return nil, fmt.Errorf("plugins: cannot relay a %T", v)
	}
	return mem.BufferSlice{mem.SliceBuffer(f.b)}, nil
}

func (frames) Unmarshal(data mem.BufferSlice, v any) error {
	f, ok := v.(*frame)
	if !ok {
		return fmt.Errorf("plugins: cannot relay a %T", v)
	}
	f.b = data.Materialize()
	return nil
}

// Name is proto's, which the messages are, so the plugin decodes them.
func (frames) Name() string { return "proto" }
