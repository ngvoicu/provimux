package musecode

import (
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
)

// The window the operator set (Home mode's ProvimuxOperatorWindow) is told as they set it, on the model and on each
// route that has one, over an entry's; a route without one keeps the model's window. A route's own setting is told
// only where the model's is (every route has one): otherwise it would raise what the model's routes tell.
func TestProvimuxApplyValuesOperatorWindow(t *testing.T) {
	entryWindow := 1000000
	inputs := []ModelInput{{ID: "provimux-test-model", MaxContextLength: 999999, ProvimuxOperatorWindow: 200000,
		Routes: []ModelRoute{{Provider: "codex", ProvimuxOperatorWindow: 300000}, {Provider: "claude", MaxContextLength: 999999}}}}
	provimuxApplyValues(inputs, func(string) modellists.ModelValues { return modellists.ModelValues{Window: &entryWindow} })
	in := inputs[0]
	if in.ContextLength != 200000 || in.MaxContextLength != 0 {
		t.Fatalf("model: %d %d", in.ContextLength, in.MaxContextLength)
	}
	if in.Routes[0].ContextLength != 300000 || in.Routes[1].ContextLength != 200000 || in.Routes[1].MaxContextLength != 0 {
		t.Fatalf("routes: %+v", in.Routes)
	}
	unset := []ModelInput{{ID: "provimux-test-model", Routes: []ModelRoute{{Provider: "codex", ProvimuxOperatorWindow: 300000}, {Provider: "claude"}}}}
	provimuxApplyValues(unset, nil)
	if unset[0].ContextLength != 0 || unset[0].Routes[0].ContextLength != 0 || unset[0].Routes[1].ContextLength != 0 {
		t.Fatalf("a route without a setting: %+v", unset[0])
	}
}
