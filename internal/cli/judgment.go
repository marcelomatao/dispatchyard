package cli

import (
	"fmt"
	"io"
	"os"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/judgment"
	"github.com/marcelomatao/dispatchyard/internal/judgment/agent"
	"github.com/marcelomatao/dispatchyard/internal/server"
)

// openJudgment sets sessions to have the judgment agent answer blockers, if
// s turns it on. It refuses a system where the agent cannot be caged.
func openJudgment(s config.Settings, sessions *server.AgentSessions) error {
	small, top, calls, on := s.Judgment()
	if !on {
		return nil
	}
	if !agent.Supported {
		return fmt.Errorf("judgment_model is set, but the judgment agent runs only on Linux, on amd64 or arm64")
	}
	exe, err := os.Executable()
	if err != nil {
		return fmt.Errorf("find this program, which is the judgment agent too: %w", err)
	}
	sessions.Judgment = &server.Judgment{Small: judgment.Model(small), Top: judgment.Model(top), CallsAnHour: calls,
		Agent: judgment.Command(exe, "judgment", "agent")}
	return nil
}

// runJudgmentAgent runs judgment agent, which the broker runs for each
// digest: it gives up all but its standard input and output, and only then
// reads the digest.
func runJudgmentAgent(stdin io.Reader, stdout, stderr io.Writer) int {
	if err := agent.Enter(); err != nil {
		printf(stderr, "dispatchyard judgment agent: %v\n", err)
		return 1
	}
	if err := agent.Run(stdin, stdout); err != nil {
		printf(stderr, "dispatchyard judgment agent: %v\n", err)
		return 1
	}
	return 0
}
