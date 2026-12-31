//go:build integration && linux

package rego_test

import (
	"fmt"
	"strings"
	"testing"
	"time"

	policyv1 "github.com/marcelomatao/dispatchyard/api/dispatchyard/plugin/policy/v1"
	"github.com/marcelomatao/dispatchyard/cmd/dispatchyard-rego/rego"
	"github.com/marcelomatao/dispatchyard/internal/plugins/plugintest"
	"github.com/marcelomatao/dispatchyard/sdk/go/plugin/contract"
)

// The program, in the sandbox the broker runs it in, keeps the policy protocol's promises.
// A policy that OPA would compile for hours is refused in the broker's time,
// and the next one is read.
func TestIntegrationTheRegoPluginKeepsThePolicyProtocol(t *testing.T) {
	_, approved := plugintest.Install(t, "github.com/marcelomatao/dispatchyard/cmd/dispatchyard-rego", "dispatchyard-rego", rego.Manifest, nil)
	conn := plugintest.StartSandboxed(t, approved, "../../..").Conn
	const head = "package dispatchyard\n"
	texts := contract.PolicyTexts{
		OnlyBuildBot: head + `choose contains "retry" if { input.agent == "build-bot"; input.kind == "retry-flaky-test" }`,
		Both:         head + `choose contains o if some o in input.options`,
		Foreign:      head + `choose contains "launch"`,
		Broken:       head + `choose contains`,
	}
	contract.Policy(t, conn, texts)

	var long strings.Builder
	long.WriteString(head + "a0 := [\"x\", \"x\"]\nb0 := [\"x\", \"x\"]\n")
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&long, "a%d := [a%d, a%d]\nb%d := [b%d, b%d]\n", i, i-1, i-1, i, i-1, i-1)
	}
	long.WriteString(`choose contains "retry" if a30 == b30`)
	c := policyv1.NewPolicyClient(conn)
	start := time.Now()
	if r, err := c.Check(t.Context(), &policyv1.CheckRequest{Policy: long.String()}); err != nil || r.GetProblem() == "" || time.Since(start) > 2*time.Second {
		t.Errorf("Check of a policy that takes hours = %v, %v after %v", r, err, time.Since(start))
	}
	if r, err := c.Check(t.Context(), &policyv1.CheckRequest{Policy: texts.Both}); err != nil || r.GetProblem() != "" {
		t.Errorf("Check of the next one = %v, %v", r, err)
	}
}
