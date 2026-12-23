package keeperpin

import (
	"net/http"
	"slices"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/proxyutil"
)

const MoonshotHost = "api.moonshot.ai"

// MoonshotBase accepts just the two equivalent HTTPS authorities and the
// base path to which the compat executor appends /chat/completions.
func MoonshotBase(base string) bool {
	base = strings.TrimSuffix(strings.TrimSpace(base), "/")
	return base == "https://"+MoonshotHost+"/v1" || base == "https://"+MoonshotHost+":443/v1"
}

// MoonshotDirect reports whether a send under setting reaches Moonshot without
// a proxy.
func MoonshotDirect(setting proxyutil.Setting) bool {
	return direct(setting, "https://"+MoonshotHost+"/v1/chat/completions")
}

// direct consults the environment only if the effective setting inherits it.
// Explicit direct and none both bypass environment proxies.
func direct(setting proxyutil.Setting, endpoint string) bool {
	switch setting.Mode {
	case proxyutil.ModeDirect:
		return true
	case proxyutil.ModeInherit:
		req, err := http.NewRequest(http.MethodPost, endpoint, nil)
		if err != nil {
			return false
		}
		env, err := http.ProxyFromEnvironment(req)
		return err == nil && env == nil
	}
	return false
}

// MoonshotPayload is read both before translation and after payload rules.
// The only supported cache is implicit. A marker on a nested content part
// also disqualifies the request, even if translation would discard it.
func MoonshotPayload(raw []byte) (ojson.Result, bool) {
	body, ok := Object(raw)
	if !ok || body.Get("previous_response_id").Exists() || body.Get("service_tier").Exists() {
		return body, false
	}
	if n := body.Get("n"); n.Exists() && n.Raw != "1" {
		return body, false
	}
	return body, !hasField(body, "prompt_cache_options", "prompt_cache_retention", "cache_control")
}

func hasField(value ojson.Result, names ...string) bool {
	return !eachField(value, func(name string, _ ojson.Result) bool { return !slices.Contains(names, name) })
}

// eachField visits the members of value at every depth until visit returns
// false, and reports whether it visited them all.
func eachField(value ojson.Result, visit func(name string, member ojson.Result) bool) bool {
	more := true
	value.ForEach(func(key, child ojson.Result) bool {
		more = !value.IsObject() || visit(key.String(), child)
		if more && (child.IsArray() || child.IsObject()) {
			more = eachField(child, visit)
		}
		return more
	})
	return more
}
