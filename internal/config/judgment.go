package config

import (
	"strconv"
	"strings"
)

// The bounds of judgment_calls_an_hour. One digest may take two calls.
const (
	minJudgmentCalls = 2
	maxJudgmentCalls = 10_000
)

// Model is a model and the account of the model-account plugin to call it
// with.
type Model struct{ Account, Name string }

// parseModel reads "account/model". A model's own name may hold slashes.
func parseModel(s string) (Model, bool) {
	account, name, ok := strings.Cut(s, "/")
	return Model{Account: account, Name: name}, ok && account != "" && name != "" && !strings.ContainsAny(s, " \t\r\n")
}

// Judgment returns the models of the judgment agent, top the zero Model
// when there is none, and the most calls an hour, 0 for the default. The
// settings must be valid; on is false when the agent is off.
func (s Settings) Judgment() (small, top Model, callsAnHour int, on bool) {
	small, on = parseModel(s.JudgmentModel)
	if s.JudgmentTopModel != "" {
		top, _ = parseModel(s.JudgmentTopModel)
	}
	callsAnHour, _ = strconv.Atoi(s.JudgmentCallsAnHour)
	return small, top, callsAnHour, on
}

// checkJudgment checks the judgment agent's settings.
func (s Settings) checkJudgment(p *problems) {
	for _, f := range []struct{ name, value string }{
		{"judgment_model", s.JudgmentModel}, {"judgment_top_model", s.JudgmentTopModel}} {
		if _, ok := parseModel(f.value); f.value != "" && !ok {
			p.invalidf("%s is %q; write it as account/model", f.name, f.value)
		}
	}
	if n, err := strconv.Atoi(s.JudgmentCallsAnHour); s.JudgmentCallsAnHour != "" && (err != nil || n < minJudgmentCalls || n > maxJudgmentCalls) {
		p.invalidf("judgment_calls_an_hour is %q; it is a number from %d to %d", s.JudgmentCallsAnHour, minJudgmentCalls, maxJudgmentCalls)
	}
	switch {
	case s.JudgmentModel == "" && (s.JudgmentTopModel != "" || s.JudgmentCallsAnHour != ""):
		p.invalidf("judgment_top_model or judgment_calls_an_hour is set without judgment_model, which turns the judgment agent on")
	case s.JudgmentModel != "" && s.ModelAccountsPlugin == "":
		p.invalidf("judgment_model is set without model_accounts_plugin, which calls it")
	}
}
