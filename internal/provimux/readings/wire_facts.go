package readings

import (
	"slices"
	"strings"

	"github.com/MoeForge/moego/json"
)

// ObserveCacheBody supplies facts from the final cacheable request and, when
// applicable, the observed content block. It leaves other facts intact.
func ObserveCacheBody(r *Reading, f Facts, body, block json.RawMessage) Facts {
	var request, prefix map[string]any
	if r == nil || json.Unmarshal(body, &request) != nil || request == nil {
		return f
	}
	_ = json.Unmarshal(block, &prefix)
	switch {
	case r.Provider == "vercel":
		f.RequestOption = new("caching:other")
		if request["caching"] == "auto" {
			f.RequestOption = new("caching:auto")
		}
		f.CacheHint = cacheHint(request["cache_ttl"])
	case r.Provider == "openai" && f.API != nil && *f.API == "responses":
		ttl := atPointer(prefix, "/prompt_cache_breakpoint/ttl")
		if _, absent := ttl.(absentValue); absent || ttl == nil {
			ttl = atPointer(request, "/prompt_cache_options/ttl")
		}
		f.CacheHint = cacheHint(ttl)
	default:
		var options []RetentionOption
		if r.Cache.Retention != nil {
			options = r.Cache.Retention.Options
		}
		var best *RetentionOption
		for i := range options {
			option := &options[i]
			if len(option.Settings) == 0 || best != nil && len(option.Settings) <= len(best.Settings) ||
				!option.When.Applies(f) {
				continue
			}
			if !slices.ContainsFunc(option.Settings, func(setting Setting) bool {
				root := request
				if setting.Scope == "content_block" {
					root = prefix
				}
				var expected any
				return setting.Location != "body" || json.Unmarshal(setting.Value, &expected) != nil ||
					!sameScalar(atPointer(root, setting.Path), expected)
			}) {
				best = option
			}
		}
		f.CacheHint = new("none")
		if best != nil {
			f.CacheHint = &best.Profile
		}
	}
	return f
}

func cacheHint(value any) *string {
	if text, ok := value.(string); ok && text != "" {
		return &text
	}
	return new("none")
}

func atPointer(root map[string]any, path string) any {
	var value any = root
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		object, ok := value.(map[string]any)
		if !ok {
			return absentValue{}
		}
		key := strings.ReplaceAll(strings.ReplaceAll(part, "~1", "/"), "~0", "~")
		value, ok = object[key]
		if !ok {
			return absentValue{}
		}
	}
	return value
}

type absentValue struct{}

func sameScalar(actual, expected any) bool {
	switch expected.(type) {
	case nil, string, bool, float64:
		return actual == expected
	default:
		return false
	}
}

// ObserveRequestFacts recognizes the upstream API from its transport path and
// retains only facts from the supported wire dimensions.
func ObserveRequestFacts(path string, body json.RawMessage) Facts {
	var facts Facts
	switch {
	case strings.HasSuffix(path, "/messages"):
		facts.API = new("messages")
	case strings.HasSuffix(path, "/responses") || strings.HasSuffix(path, "/responses/compact"):
		facts.API = new("responses")
	case strings.HasSuffix(path, "/chat/completions"):
		facts.API = new("chat-completions")
	case strings.HasSuffix(path, ":generateContent") || strings.HasSuffix(path, ":streamGenerateContent"):
		facts.API = new("generate-content")
	}
	var request map[string]any
	if facts.API != nil && json.Unmarshal(body, &request) == nil && request != nil {
		facts.Batch = new(false)
	}
	if host := strings.ToLower(path); strings.HasSuffix(host, "/batch") {
		facts.Batch = new(true)
	}
	return facts
}
