package keeperpin

import (
	"slices"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/proxyutil"
)

const OpenRouterHost = "openrouter.ai"

// OpenRouterRouting lists the top-level fields that take a request off
// OpenRouter's default route, the one a quoted entry prices and times: its
// provider preferences, its fallback models (billed as the model that
// answered), its plugins (billed apart), a preset, which can store any of
// these, and route, the deprecated name of a provider sorting option.
var OpenRouterRouting = []string{"provider", "models", "plugins", "preset", "route"}

// OpenRouterBase accepts OpenRouter's own API and none of its subdomains.
func OpenRouterBase(base string) bool {
	base = strings.TrimSuffix(strings.TrimSpace(base), "/")
	return base == "https://"+OpenRouterHost+"/api/v1" || base == "https://"+OpenRouterHost+":443/api/v1"
}

// OpenRouterDirect reports whether a send under setting reaches OpenRouter
// without a proxy.
func OpenRouterDirect(setting proxyutil.Setting) bool {
	return direct(setting, "https://"+OpenRouterHost+"/api/v1/chat/completions")
}

// OpenRouterPayload reads a request before translation, which would drop the
// fields refused here. The gateway places the cache markers itself, so a
// request that brings its own disqualifies too.
func OpenRouterPayload(raw []byte) (ojson.Result, bool) {
	body, ok := openRouterBody(raw)
	return body, ok && !hasField(body, "cache_control")
}

// OpenRouterWire reads the final request, after payload rules, and the terms of
// its cache: the markers the gateway places, all of the default lifetime, on
// the conversation its one X-Session-Id names. A session_id in the body would
// win over that header. Every tool must be a function: those OpenRouter runs
// itself, such as openrouter:web_search, are billed apart from the entry.
func OpenRouterWire(raw []byte, sessions []string) (body ojson.Result, terms Terms, ok bool) {
	body, ok = openRouterBody(raw)
	if !ok || len(sessions) != 1 || sessions[0] == "" || body.Get("session_id").Exists() || openRouterRouted(body.Get("model").String()) || !onlyFunctionTools(body.Get("tools")) {
		return body, terms, false
	}
	marked := false
	plain := eachField(body, func(name string, member ojson.Result) bool {
		if name != "cache_control" {
			return true
		}
		marked = true
		return member.Raw == `{"type":"ephemeral"}`
	})
	return body, Terms{SessionID: sessions[0]}, marked && plain
}

func onlyFunctionTools(tools ojson.Result) bool {
	if !tools.Exists() {
		return true
	}
	return tools.IsArray() && !slices.ContainsFunc(tools.Array(), func(tool ojson.Result) bool {
		return !tool.IsObject() || tool.Get("type").String() != "function"
	})
}

// openRouterRouted reports a model whose serving price is not its entry's: a
// router, which picks the model itself, a preset, the :nitro and :floor
// variants, which also route to priority and flex tiers, or :online, which adds
// a web search billed apart.
func openRouterRouted(model string) bool {
	return model == "auto" || strings.HasPrefix(model, "openrouter/") || strings.Contains(model, "@preset/") ||
		strings.HasSuffix(model, ":nitro") || strings.HasSuffix(model, ":floor") || strings.HasSuffix(model, ":online")
}

func openRouterBody(raw []byte) (ojson.Result, bool) {
	body, ok := Object(raw)
	if !ok || hasField(body, "prompt_cache_options", "prompt_cache_retention", "prompt_cache_breakpoint") ||
		body.Get("previous_response_id").Exists() || body.Get("service_tier").Exists() {
		return body, false
	}
	for _, name := range OpenRouterRouting {
		if body.Get(name).Exists() {
			return body, false
		}
	}
	n := body.Get("n")
	return body, !n.Exists() || n.Raw == "1"
}
