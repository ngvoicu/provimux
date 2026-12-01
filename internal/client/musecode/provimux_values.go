package musecode

import (
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

// ProvimuxValuesLoader returns, for the caller of c, the values of the entries a model's routes name
// (sdk/api/handlers, ProvimuxModelValues; prices-and-cache.md 4.0).
type ProvimuxValuesLoader func(c *gin.Context) func(modelID string) modellists.ModelValues

// SetProvimuxValues sets the reader of a model's values. Without one every value is unknown.
func (h *Handler) SetProvimuxValues(loader ProvimuxValuesLoader) {
	if h == nil {
		return
	}
	h.mu.Lock()
	h.provimuxValues = loader
	h.mu.Unlock()
}

// provimuxApplyValues writes on each model of the catalog, and on each of its routes, the window, output limit,
// reasoning levels and kinds of input of the entries its routes name, in place of the registry's, Home's or the static
// catalog's: no limit, no reasoning level and text alone where unknown. The window the operator set themselves
// (handlers.ProvimuxModelValues; in Home mode ProvimuxOperatorWindow) is told as they set it. What the gateway sends is shaped elsewhere
// and is not changed.
func provimuxApplyValues(inputs []ModelInput, values func(string) modellists.ModelValues) {
	for i := range inputs {
		var v modellists.ModelValues
		if values != nil {
			v = values(inputs[i].ID)
		}
		window, output := 0, 0
		if v.Window != nil {
			window = *v.Window
		}
		if inputs[i].ProvimuxOperatorWindow > 0 { // what the operator set is told as they set it (Home mode)
			window = inputs[i].ProvimuxOperatorWindow
		}
		if v.MaxOutput != nil {
			output = *v.MaxOutput
		}
		var thinking *registry.ThinkingSupport
		if v.LevelsKnown && len(v.Levels) > 0 {
			thinking = &registry.ThinkingSupport{Levels: append([]string(nil), v.Levels...)}
		}
		var kinds []string
		if v.InputKindsKnown {
			kinds = append([]string(nil), v.InputKinds...)
		}
		in := &inputs[i]
		in.ContextLength, in.MaxContextLength, in.MaxCompletionTokens, in.InputTokenLimit, in.OutputTokenLimit = window, 0, output, 0, 0
		in.Thinking, in.ExplicitThinking = thinking, true
		in.SupportedInputModalities, in.ExplicitInputModalities = kinds, true
		in.ProvimuxValuesOnly = true
		for j := range in.Routes {
			route := &in.Routes[j]
			routeWindow := window
			// A route's own setting only where the model's is told: a route without one may hold less (R8).
			if inputs[i].ProvimuxOperatorWindow > 0 && route.ProvimuxOperatorWindow > 0 {
				routeWindow = route.ProvimuxOperatorWindow
			}
			route.ContextLength, route.MaxContextLength, route.MaxCompletionTokens, route.InputTokenLimit, route.OutputTokenLimit = routeWindow, 0, output, 0, 0
			route.Thinking, route.ExplicitThinking = thinking, true
			route.SupportedInputModalities, route.ExplicitInputModalities = kinds, true
			route.ProvimuxValuesOnly = true
		}
	}
}
