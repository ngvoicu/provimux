package handlers

import (
	"slices"
	"sort"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Provimux: what a model list tells a client of a model's window, output limit, reasoning levels and kinds of input
// (rows 12, 13, 19 and 20 of providers.dev's reading rules). They are the values of the entries the model's routes
// name, read as providers.dev publishes them (modellists.ValuesOf: R2, R7, R8), and unknown otherwise: never the
// catalog's, the vendor's list's or a default. The catalog and the vendor's list still shape the requests the gateway
// sends; they are not told to a client as the model's.
//
// The entries of a model are, for each enabled account that serves it in the order they are tried, the entries the
// caller's own answers from that account named (answered-by.md 4.4), else the entry the gateway expects for it there
// (contract 2's expected). An account that names neither makes every value of the model unknown (R8: a limit is
// unknown where one of the entries that may serve states none, and an account with no entry states none). With
// providers.dev off (models.published-lists false, Home mode) every value is unknown but the operator's own window.

// ProvimuxModelValues returns the reader of a model's values for the caller of c.
//
// What the operator set themselves is told as they set it: a max-context-length the configuration sets explicitly
// for a model on an account (oauth-settings, or a key's own model entry) is that account's window for the model, in
// place of its entry's, for this gateway's clients alone. It is never a default or a catalog value (the registry
// holds MaxContextLength only from the configuration). The model's window is then the smallest of its accounts'
// windows, unknown where an account has neither its own setting nor an entry stating one (R8); every other value is
// still the entries' alone.
func (h *BaseAPIHandler) ProvimuxModelValues(c *gin.Context) func(modelID string) modellists.ModelValues {
	unknown := func(string) modellists.ModelValues { return modellists.ModelValues{} }
	if h == nil || h.AuthManager == nil {
		return unknown
	}
	inForce := registry.ProvimuxPublishedListsInForce()
	client := ""
	if c != nil {
		if key, exists := c.Get("userApiKey"); exists {
			if text, ok := key.(string); ok {
				client = coreauth.ProvimuxClientRef(text)
			}
		}
	}
	type route struct {
		auth     *coreauth.Auth
		priority int
		operator int // the window the operator set for the model on this account, 0 for none
	}
	routes := map[string][]route{}
	operatorSet := map[string]bool{}
	modelRegistry := registry.GetGlobalRegistry()
	for _, auth := range h.AuthManager.List() {
		if auth == nil || auth.Disabled {
			continue
		}
		for _, model := range modelRegistry.GetModelsForClient(auth.ID) {
			if model != nil && model.ID != "" {
				routes[model.ID] = append(routes[model.ID], route{auth: auth, priority: auth.Priority(), operator: model.MaxContextLength})
				if model.MaxContextLength > 0 {
					operatorSet[model.ID] = true
				}
			}
		}
	}
	if !inForce && len(operatorSet) == 0 {
		return unknown
	}
	recordOn := coreauth.ProvimuxRecordOn()
	manager := h.AuthManager
	return func(modelID string) modellists.ModelValues {
		list := routes[modelID]
		// The order the accounts are tried in, as include=accounts lists them.
		sort.SliceStable(list, func(i, j int) bool {
			if list[i].priority != list[j].priority {
				return list[i].priority > list[j].priority
			}
			if list[i].auth.Provider != list[j].auth.Provider {
				return list[i].auth.Provider < list[j].auth.Provider
			}
			return list[i].auth.AuthKind() < list[j].auth.AuthKind()
		})
		var refs []string
		allNamed := inForce
		perAccount := make([][]string, len(list))
		for i, one := range list {
			if !inForce {
				break
			}
			marker := one.auth.ProvimuxAccountMarker()
			var named []string
			if marker != "" { // "": the gateway names nothing for this account (models.answered-by off)
				if recordOn {
					for _, item := range coreauth.ProvimuxAnswered(client, one.auth.ID, marker, modelID) {
						if item.Entry != "" {
							named = append(named, item.Entry)
						}
					}
				}
				if len(named) == 0 {
					if expected := manager.ProvimuxExpectedEntry(one.auth, modelID); expected != "" {
						named = []string{expected}
					}
				}
			}
			if len(named) == 0 {
				// R8: an account the name may be served by that names no entry makes every value of the name unknown.
				allNamed = false
			}
			perAccount[i] = named
			refs = append(refs, named...)
		}
		var out modellists.ModelValues
		if allNamed && len(list) > 0 {
			out = modellists.ValuesOf(refs)
		}
		if !operatorSet[modelID] {
			return out
		}
		// The operator's own window wins over the entry's on the accounts it is set for.
		var windows []int
		fromListing := false
		for i, one := range list {
			if one.operator > 0 {
				windows = append(windows, one.operator)
				continue
			}
			if len(perAccount[i]) == 0 {
				return withoutWindow(out)
			}
			own := modellists.ValuesOf(perAccount[i])
			if own.Window == nil {
				return withoutWindow(out)
			}
			windows = append(windows, *own.Window)
			fromListing = fromListing || slices.Contains(own.FromListing, "window")
		}
		if len(windows) == 0 {
			return withoutWindow(out)
		}
		window := slices.Min(windows)
		out.Window = &window
		out.FromListing = slices.DeleteFunc(slices.Clone(out.FromListing), func(field string) bool { return field == "window" })
		if fromListing {
			out.FromListing = append(out.FromListing, "window")
			sort.Strings(out.FromListing)
		}
		return out
	}
}

func withoutWindow(values modellists.ModelValues) modellists.ModelValues {
	values.Window = nil
	values.FromListing = slices.DeleteFunc(slices.Clone(values.FromListing), func(field string) bool { return field == "window" })
	return values
}

// ProvimuxWithClaudeLimits returns a Claude-format list whose models carry max_input_tokens and max_tokens as the
// model's entries give them, null where unknown. The registry's maps are not changed: each model is a shallow copy.
func ProvimuxWithClaudeLimits(data []map[string]any, values func(string) modellists.ModelValues) []map[string]any {
	out := make([]map[string]any, len(data))
	for i, model := range data {
		copied := make(map[string]any, len(model)+2)
		for key, value := range model {
			copied[key] = value
		}
		id, _ := model["id"].(string)
		v := values(id)
		copied["max_input_tokens"] = intOrNil(v.Window)
		copied["max_tokens"] = intOrNil(v.MaxOutput)
		out[i] = copied
	}
	return out
}

// ProvimuxWithGeminiValues returns a Gemini-format list whose models carry inputTokenLimit, outputTokenLimit and
// supportedInputModalities as the model's entries give them, each left out where unknown (the format has no null).
// The registry's maps are not changed.
func ProvimuxWithGeminiValues(data []map[string]any, values func(string) modellists.ModelValues) []map[string]any {
	out := make([]map[string]any, len(data))
	for i, model := range data {
		copied := make(map[string]any, len(model))
		for key, value := range model {
			copied[key] = value
		}
		delete(copied, "inputTokenLimit")
		delete(copied, "outputTokenLimit")
		delete(copied, "supportedInputModalities")
		id, _ := model["name"].(string)
		id = strings.TrimPrefix(id, "models/")
		v := values(id)
		if v.Window != nil {
			copied["inputTokenLimit"] = *v.Window
		}
		if v.MaxOutput != nil {
			copied["outputTokenLimit"] = *v.MaxOutput
		}
		if v.InputKindsKnown {
			copied["supportedInputModalities"] = append([]string{}, v.InputKinds...)
		}
		out[i] = copied
	}
	return out
}

func intOrNil(value *int) any {
	if value == nil {
		return nil
	}
	return *value
}
