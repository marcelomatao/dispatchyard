package config

import (
	"errors"
	"strings"
	"testing"
)

func TestJudgmentSettings(t *testing.T) {
	on := func(s *Settings) {
		s.PluginsFile, s.ModelAccountsPlugin = "/etc/dispatchyard/plugins.json", "model-accounts"
		s.JudgmentModel = "claude/small-model"
	}
	for name, s := range map[string]Settings{"local": goodLocal(), "cluster": goodCluster()} {
		if _, _, _, on := s.Judgment(); on {
			t.Errorf("%s: on without a model", name)
		}
		all := with(with(s, on), func(s *Settings) {
			s.JudgmentTopModel, s.JudgmentCallsAnHour = "router/maker/top:free", "120"
		})
		if err := all.Validate(); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		small, top, calls, on := all.Judgment()
		if small != (Model{"claude", "small-model"}) || top != (Model{"router", "maker/top:free"}) || calls != 120 || !on {
			t.Errorf("%s: %v, %v, %d, %v", name, small, top, calls, on)
		}
	}
	for what, change := range map[string]func(*Settings){
		"judgment_model is \"small\"":                   func(s *Settings) { s.JudgmentModel = "small" },
		"judgment_model is \"/small\"":                  func(s *Settings) { s.JudgmentModel = "/small" },
		"judgment_top_model is \"a/b c\"":               func(s *Settings) { s.JudgmentTopModel = "a/b c" },
		"judgment_calls_an_hour is \"1\"":               func(s *Settings) { s.JudgmentCallsAnHour = "1" },
		"judgment_calls_an_hour is \"many\"":            func(s *Settings) { s.JudgmentCallsAnHour = "many" },
		"set without judgment_model":                    func(s *Settings) { s.JudgmentModel, s.JudgmentTopModel = "", "a/b" },
		"judgment_model is set without model_accounts_": func(s *Settings) { s.ModelAccountsPlugin = "" },
	} {
		if err := with(with(goodLocal(), on), change).Validate(); !errors.Is(err, ErrInvalid) || !strings.Contains(err.Error(), what) {
			t.Errorf("want an ErrInvalid with %q, got %v", what, err)
		}
	}
}
