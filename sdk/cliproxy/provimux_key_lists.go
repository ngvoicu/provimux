package cliproxy

import (
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/constant"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Provimux: every API key's model list keeps itself up to date (design: key-model-lists.md).
//
// A key that is asked offers every row of its models in config.yaml exactly as written, plus every
// model its service lists that no row names (under the service's own id, built by the key type's
// own builder as a bare row), minus its excluded-models. The service's list is read by the
// live-list fetcher of live_model_lists.go, with the request the console's "Get the list from …"
// button sends, and held in memory and in the disk cache like a login's; nothing is ever written
// to config.yaml. fixed-models: true on a key's entry turns it off for that key, and
// models.live-lists: false (or home mode) for every key.
//
// A key's list never feeds the catalog's learned models: keys have list kinds of their own, which
// never equal a login type. A Gemini key on Google's own host keeps the login kind "gemini".

// List kinds of config API keys.
const (
	keyKindCompat = "openai-compatibility"
	keyKindClaude = "claude-key"
	keyKindCodex  = "codex-key"
	keyKindXAI    = "xai-key"
	keyKindMeta   = "meta-key"
	keyKindGemini = "gemini-key"
)

// Reasons a key is not asked (key.not_asked of the status endpoint).
const (
	keyNotAskedFixed      = "fixed"
	keyNotAskedLiveOff    = "live_lists_off"
	keyNotAskedNoEndpoint = "no_list_endpoint"
)

// isKeyModelListKind reports whether a list kind belongs to a config key (not a login type).
func isKeyModelListKind(kind string) bool {
	switch kind {
	case keyKindCompat, keyKindClaude, keyKindCodex, keyKindXAI, keyKindMeta, keyKindGemini:
		return true
	}
	return false
}

// keyModelListInfo is what the config says about one key: its type, its rows, whether it is asked
// and with which list kind.
type keyModelListInfo struct {
	keyType  string // openai-compatibility, claude, codex, xai, meta, gemini, interactions, vertex
	kind     string // the list kind; "" when the key is not asked
	notAsked string // "", fixed, live_lists_off, no_list_endpoint
	fixed    bool
	rows     []modelEntry
	compat   *config.OpenAICompatibility // the entry of an openai-compatibility key
}

// keyRowsOf returns a key entry's rows as model entries.
func keyRowsOf[T modelEntry](rows []T) []modelEntry {
	out := make([]modelEntry, 0, len(rows))
	for _, row := range rows {
		out = append(out, row)
	}
	return out
}

// resolveKeyModelList finds the config entry of a key whose list this design covers: every
// openai-compatibility key, and every built-in key that has rows. ok is false for logins, for a
// built-in key without rows (it keeps the catalog, or a Gemini key on Google's host its live list)
// and for a key no config entry matches. info.kind is "openai-compatibility", "claude-key",
// "codex-key", "xai-key", "meta-key" or "gemini-key" (a Gemini key on Google's host keeps the login
// kind "gemini"); kinds never equal a login type, since only login types feed learned models. A
// kind of "" comes with the reason the key is not asked in info.notAsked ("fixed", "live_lists_off",
// "no_list_endpoint").
func resolveKeyModelList(cfg *config.Config, auth *coreauth.Auth) (keyModelListInfo, bool) {
	if cfg == nil || auth == nil {
		return keyModelListInfo{}, false
	}
	var info keyModelListInfo
	if _, compatName, compat := openAICompatInfoFromAuth(auth); compat {
		entry := keyCompatEntry(cfg, auth, compatName)
		if entry == nil {
			return keyModelListInfo{}, false
		}
		info = keyModelListInfo{keyType: "openai-compatibility", kind: keyKindCompat, fixed: entry.FixedModels,
			rows: keyRowsOf(entry.Models), compat: entry}
	} else {
		if auth.AuthKind() != coreauth.AuthKindAPIKey {
			return keyModelListInfo{}, false
		}
		switch strings.ToLower(strings.TrimSpace(auth.Provider)) {
		case "claude":
			if entry := resolveConfigClaudeKeyForConfig(cfg, auth); entry != nil {
				info = keyModelListInfo{keyType: "claude", kind: keyKindClaude, fixed: entry.FixedModels, rows: keyRowsOf(entry.Models)}
			}
		case "codex":
			if entry := resolveConfigCodexKeyForConfig(cfg, auth); entry != nil {
				info = keyModelListInfo{keyType: "codex", kind: keyKindCodex, fixed: entry.FixedModels, rows: keyRowsOf(entry.Models)}
			}
		case "xai":
			if entry := resolveConfigXAIKeyForConfig(cfg, auth); entry != nil {
				info = keyModelListInfo{keyType: "xai", kind: keyKindXAI, fixed: entry.FixedModels, rows: keyRowsOf(entry.Models)}
			}
		case "meta":
			if entry := resolveConfigMetaKeyForConfig(cfg, auth); entry != nil {
				info = keyModelListInfo{keyType: "meta", kind: keyKindMeta, fixed: entry.FixedModels, rows: keyRowsOf(entry.Models)}
			}
		case constant.Gemini:
			if entry := resolveConfigGeminiKeyForConfig(cfg, auth); entry != nil {
				kind := keyKindGemini
				if liveModelListGeminiHost(auth) {
					kind = "gemini" // the login kind: Google's list, already fetched for this key (model-lists.md 13)
				}
				info = keyModelListInfo{keyType: "gemini", kind: kind, fixed: entry.FixedModels, rows: keyRowsOf(entry.Models)}
			}
		case constant.GeminiInteractions:
			if entry := resolveConfigInteractionsKeyForConfig(cfg, auth); entry != nil {
				info = keyModelListInfo{keyType: "interactions", notAsked: keyNotAskedNoEndpoint, fixed: entry.FixedModels,
					rows: keyRowsOf(entry.Models)}
			}
		case "vertex":
			if entry := resolveConfigVertexCompatKeyForConfig(cfg, auth); entry != nil {
				info = keyModelListInfo{keyType: "vertex", notAsked: keyNotAskedNoEndpoint, fixed: entry.FixedModels,
					rows: keyRowsOf(entry.Models)}
			}
		}
		if info.keyType == "" || len(info.rows) == 0 {
			return keyModelListInfo{}, false
		}
	}
	switch {
	case info.notAsked != "":
	case info.fixed:
		info.notAsked = keyNotAskedFixed
	case !cfg.Models.LiveListsOn() || cfg.Home.Enabled:
		info.notAsked = keyNotAskedLiveOff
	case info.kind == "gemini" && !liveModelListAsked["gemini"]:
		info.notAsked = keyNotAskedNoEndpoint
	}
	if info.notAsked != "" {
		info.kind = ""
	}
	return info, true
}

// keyCompatEntry finds an openai-compatibility key's endpoint, its entry, with the match upstream's
// registration uses (registerModelsForAuthWithCache): the credential's config index only while the
// entry there is still its endpoint (provider name and base URL, openAICompatMatchesAuth), else the
// first entry with its name and base URL, or, for an older credential without a base URL, its name.
// A credential keeps its old index until the watcher hands out the refreshed one, so after another
// endpoint is inserted ahead of it the index names that other endpoint: it is never trusted alone.
// A disabled entry registers nothing and counts as none. Registration (the hook in
// registerModelsForAuthWithCache), the excluded-models, fixed-models, live-list eligibility and the
// status row all read the entry through this one function.
func keyCompatEntry(cfg *config.Config, auth *coreauth.Auth, compatName string) *config.OpenAICompatibility {
	if cfg == nil || auth == nil {
		return nil
	}
	var attrBase string
	if auth.Attributes != nil {
		if name := strings.TrimSpace(auth.Attributes["compat_name"]); name != "" {
			compatName = name
		}
		attrBase = strings.TrimSpace(auth.Attributes["base_url"])
	}
	if entry := configEntryForAuthIndex(auth, cfg.OpenAICompatibility); entry != nil && !entry.Disabled &&
		openAICompatMatchesAuth(entry.Name, entry.BaseURL, compatName, auth) {
		return entry
	}
	for i := range cfg.OpenAICompatibility {
		entry := &cfg.OpenAICompatibility[i]
		if entry.Disabled {
			continue
		}
		if attrBase != "" {
			if openAICompatMatchesAuth(entry.Name, entry.BaseURL, compatName, auth) {
				return entry
			}
		} else if strings.EqualFold(strings.TrimSpace(entry.Name), strings.TrimSpace(compatName)) {
			return entry
		}
	}
	return nil
}

// liveModelListKindFor is the list the fetcher keeps for an auth: a login's type, a key's list kind,
// or "" when nothing is fetched for it. A Gemini key on Google's host without rows keeps its login
// kind, unless its entry says fixed-models: true.
func liveModelListKindFor(cfg *config.Config, auth *coreauth.Auth) string {
	if auth == nil {
		return ""
	}
	if info, ok := resolveKeyModelList(cfg, auth); ok {
		return info.kind
	}
	provider := liveModelListProvider(auth)
	if provider == "gemini" && keyGeminiFixed(cfg, auth) {
		return ""
	}
	return provider
}

// keyFixedAttr reports whether a config key's credential says fixed-models: true (the attribute the
// synthesizer writes). Status readers that have no config use it.
func keyFixedAttr(auth *coreauth.Auth) bool {
	return auth != nil && auth.AuthKind() == coreauth.AuthKindAPIKey && auth.Attributes["fixed_models"] == "true"
}

// keyGeminiFixed reports whether a Gemini key's config entry says fixed-models: true.
func keyGeminiFixed(cfg *config.Config, auth *coreauth.Auth) bool {
	if auth == nil || auth.AuthKind() != coreauth.AuthKindAPIKey {
		return false
	}
	entry := resolveConfigGeminiKeyForConfig(cfg, auth)
	return entry != nil && entry.FixedModels
}

// liveModelListKind is liveModelListKindFor with the service's current config.
func (s *Service) liveModelListKind(auth *coreauth.Auth) string {
	return liveModelListKindFor(s.currentConfig(), auth)
}
