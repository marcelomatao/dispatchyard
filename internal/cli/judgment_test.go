package cli

import (
	"strings"
	"testing"

	"github.com/marcelomatao/dispatchyard/internal/config"
	"github.com/marcelomatao/dispatchyard/internal/judgment"
	"github.com/marcelomatao/dispatchyard/internal/judgment/agent"
	"github.com/marcelomatao/dispatchyard/internal/server"
)

// The judgment agent is off until the settings name a model, and never on
// where it cannot be caged.
func TestOpenJudgment(t *testing.T) {
	var sessions server.AgentSessions
	if err := openJudgment(config.Settings{}, &sessions); err != nil || sessions.Judgment != nil {
		t.Errorf("off: %+v, %v", sessions.Judgment, err)
	}
	err := openJudgment(config.Settings{JudgmentModel: "claude/small", JudgmentTopModel: "gpt/top", JudgmentCallsAnHour: "9"}, &sessions)
	if !agent.Supported {
		if err == nil || !strings.Contains(err.Error(), "only on Linux") || sessions.Judgment != nil {
			t.Errorf("no cage here: %+v, %v", sessions.Judgment, err)
		}
		return
	}
	j := sessions.Judgment
	if err != nil || j == nil || j.Small != (judgment.Model{Account: "claude", Name: "small"}) ||
		j.Top != (judgment.Model{Account: "gpt", Name: "top"}) || j.CallsAnHour != 9 || j.Agent == nil {
		t.Errorf("on: %+v, %v", j, err)
	}
}
