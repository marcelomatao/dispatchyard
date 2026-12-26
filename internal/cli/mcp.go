package cli

import (
	"context"
	"flag"
	"io"
	"os"

	"github.com/marcelomatao/dispatchyard/internal/observe"
	mcptransport "github.com/marcelomatao/dispatchyard/internal/transport/mcp"
)

// mcpFlags adds the mcp command's flags to fs. The command is what an
// agent starts to reach a local broker: it speaks MCP on stdin and stdout
// and passes each call to the broker's MCP socket. Its log goes to stderr,
// since stdout is the MCP channel.
func mcpFlags(fs *flag.FlagSet) runFunc {
	socket := fs.String("socket", "",
		"`path` of the broker's MCP socket, as given to `dispatchyard server --mcp-socket` "+
			"(default the one of dispatchyard up); "+
			"this command speaks MCP on stdin and stdout and passes every call to the broker there")
	return func(ctx context.Context, version string, stdout, stderr io.Writer) int {
		if *socket == "" {
			path, ok := upSocket(home.mcpSocket)
			if !ok {
				printf(stderr, "dispatchyard mcp: no broker is running: start one with dispatchyard up, "+
					"or give --socket, the path the broker was started with as `dispatchyard server --mcp-socket PATH`\n")
				return 2
			}
			*socket = path
		}
		log := observe.NewLogger(stderr, nil)
		err := mcptransport.ServeStdio(ctx, mcptransport.StdioOptions{
			SocketPath: *socket,
			In:         os.Stdin,
			Out:        nopCloser{stdout},
			Version:    version,
			Logger:     log,
		})
		if err != nil {
			log.ErrorContext(ctx, "mcp failed", "err", err)
			return 1
		}
		return 0
	}
}

// nopCloser is a writer whose Close does nothing, so the process's stdout
// stays open to the end.
type nopCloser struct{ io.Writer }

func (nopCloser) Close() error { return nil }
