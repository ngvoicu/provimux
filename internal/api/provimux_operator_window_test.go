package api

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// In Home mode the one window a list tells is the operator's own max-context-length: the smallest of the model's
// routes', and none where a route has none (Home's own value is never told).
func TestProvimuxHomeOperatorWindow(t *testing.T) {
	cfg := &config.Config{OAuthSettings: map[string][]config.OAuthModelSetting{
		"codex":  {{Name: "provimux-test-model", MaxContextLength: 300000}},
		"claude": {{Name: "provimux-test-model", MaxContextLength: 200000}},
	}}
	route := func(provider string) homeModelRoute {
		return homeModelRoute{provider: provider, modelName: "provimux-test-model", maxContextLength: 999999}
	}
	cases := []struct {
		name  string
		entry homeModelEntry
		want  int
	}{
		{"one route", homeModelEntry{id: "provimux-test-model", routes: []homeModelRoute{route("codex-pro")}}, 300000},
		{"the smallest of two set", homeModelEntry{id: "provimux-test-model", routes: []homeModelRoute{route("codex"), route("claude")}}, 200000},
		{"a route with none", homeModelEntry{id: "provimux-test-model", routes: []homeModelRoute{route("codex"), route("gemini")}}, 0},
		{"providers only", homeModelEntry{id: "provimux-test-model", providers: []string{"codex"}, maxContextLength: 999999}, 300000},
		{"nothing set", homeModelEntry{id: "provimux-test-other", routes: []homeModelRoute{{provider: "codex", maxContextLength: 999999}}}, 0},
	}
	for _, c := range cases {
		if got := provimuxHomeModelOperatorWindow(c.entry, cfg); got != c.want {
			t.Errorf("%s: %d, want %d", c.name, got, c.want)
		}
	}
	if got := provimuxHomeModelOperatorWindow(cases[0].entry, nil); got != 0 {
		t.Errorf("no config: %d", got)
	}
}
