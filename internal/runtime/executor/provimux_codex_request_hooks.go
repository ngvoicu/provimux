package executor

import (
	"net/http"
	"strconv"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/httpfetch"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// Provimux: what codex_executor_request.go calls: the keeper boundary of a Codex send, the prompt cache lifetime an
// API key's caller asks for, and whose identity a request carries.

// codexKeeperRequest is the keeper boundary of a main Responses send. A login's
// proof checks the workspace its Chatgpt-Account-Id header names.
func codexKeeperRequest(auth *cliproxyauth.Auth, cfg *config.Config, secret string, doc *ojson.Doc, track func(*http.Client) *http.Client) helps.KeeperCodexRequest {
	keeper := helps.KeeperCodexRequest{Auth: auth, Config: cfg, Secret: secret, Doc: doc, Track: track, Login: !codexAuthUsesAPIKey(auth)}
	if keeper.Login && auth != nil {
		keeper.AccountID, _ = auth.Metadata["account_id"].(string)
	}
	return keeper
}

// sendCodexKeeperRequest is client.Do at the Codex keeper boundary: the main
// Responses sends pass their keeper proof, and a guarded attempt is refused at
// any other send. A guarded send is proved identity bytes, so it never takes
// the zstd retry. An ordinary turn sent compressed records no wire, so no
// keeper pin can follow it.
func sendCodexKeeperRequest(client httpfetch.Doer, req *http.Request, compressed bool, keeper []helps.KeeperCodexRequest) (*http.Response, error) {
	attempt := keeperpin.CurrentAttempt(req.Context())
	if attempt == nil {
		return client.Do(req)
	}
	if attempt.Admit != nil && len(keeper) != 1 {
		return nil, keeperpin.ErrRefused
	}
	if len(keeper) == 1 && (attempt.Admit != nil || !compressed) {
		return keeper[0].Do(client, req, attempt)
	}
	attempt.Wire = nil
	return client.Do(req)
}

// observeCodexKeeperAnswer has the keeper wire of an attempt, if it has one,
// read the successful answer as the caller does.
func observeCodexKeeperAnswer(req *http.Request, resp *http.Response) {
	attempt := keeperpin.CurrentAttempt(req.Context())
	if attempt != nil && attempt.Wire != nil && resp.StatusCode >= 200 && resp.StatusCode < 300 {
		resp.Body = &keeperpin.ResponsesStream{ReadCloser: resp.Body, Wire: attempt.Wire}
	}
}

// codexAPIKeyPromptCacheTTL returns the explicit non-empty string
// prompt_cache_options.ttl supplied by a Responses caller when the credential is
// an API key. OAuth and SIWC credentials reject prompt_cache_options, so they
// keep the translator's removal. Other source formats are left alone: the field
// is a Responses API setting, and a Claude-format prompt_cache_options carries
// Claude semantics.
func codexAPIKeyPromptCacheTTL(auth *cliproxyauth.Auth, from sdktranslator.Format, source []byte) string {
	if len(source) == 0 || !codexAuthUsesAPIKey(auth) {
		return ""
	}
	if from != sdktranslator.FormatOpenAIResponse && from != sdktranslator.FormatCodex {
		return ""
	}
	val := ojson.GetBytesNoCopy(source, "prompt_cache_options.ttl")
	if val.Type != ojson.String {
		return ""
	}
	return strings.TrimSpace(val.String())
}

// syncCodexAPIKeyPromptCacheTTLDoc restores the caller's prompt_cache_options.ttl
// on requests sent with an API key, without injecting a default. Only ttl is
// carried: prompt_cache_options.mode and prompt_cache_breakpoint markers stay
// removed for every credential, so implicit caching keeps working.
func syncCodexAPIKeyPromptCacheTTLDoc(doc *ojson.Doc, auth *cliproxyauth.Auth, from sdktranslator.Format, source []byte) bool {
	if doc == nil {
		return false
	}
	ttl := codexAPIKeyPromptCacheTTL(auth, from, source)
	if ttl == "" {
		return false
	}
	return helps.SetStringIfDifferentDoc(doc, "prompt_cache_options.ttl", ttl)
}

// syncCodexAPIKeyPromptCacheTTL is the byte form of syncCodexAPIKeyPromptCacheTTLDoc,
// used on the translated original request so payload default rules see the
// caller's value as present.
func syncCodexAPIKeyPromptCacheTTL(body []byte, auth *cliproxyauth.Auth, from sdktranslator.Format, source []byte) []byte {
	ttl := codexAPIKeyPromptCacheTTL(auth, from, source)
	if ttl == "" {
		return body
	}
	return helps.SetStringIfDifferent(body, "prompt_cache_options.ttl", ttl)
}

// ensureCodexUserAgent sets the User-Agent of a request that has none: for an
// API key the caller's or CPA's own, never Codex's (codexAPIKeyOptsIntoCloaking).
func ensureCodexUserAgent(target, clientHeaders http.Header, cfg *config.Config, auth *cliproxyauth.Auth) {
	if codexAuthUsesAPIKey(auth) {
		ensureHeaderWithPriority(target, clientHeaders, "User-Agent", "", codexAPIKeyUserAgent())
		return
	}
	cfgUserAgent, _ := codexHeaderDefaults(cfg, auth)
	ensureHeaderWithConfigPrecedence(target, clientHeaders, "User-Agent", cfgUserAgent, codexUserAgent)
}

// isCodexIdentityHeader reports whether a model's override header is Codex's
// identity. Those are applied only when the request is cloaked (the decision
// applyCodexCloakingHeaders makes), so an API key that did not opt in, or a
// login with cloaking turned off, keeps the caller's or CPA's own. Other
// override headers always apply.
func isCodexIdentityHeader(name string) bool {
	return strings.EqualFold(name, "User-Agent") || strings.EqualFold(name, "Originator")
}

// codexAPIKeyOptsIntoCloaking reports whether an API key's own entry says
// disable-codex-cloaking: false, read from the attribute the synthesizer sets
// or, without it, from the matching codex-api-key entry. An omitted value does
// not opt in, and the global setting is not consulted.
//
// Cloaking is for the ChatGPT/Codex login: OpenAI treats an API-key request that
// names itself Codex as Codex usage on that key and can refuse it (400
// codex_byok_restricted_by_api_credit_promo). So an API key is not cloaked
// unless its own entry opts in (a third-party Codex relay, for example). For a
// login, codex.disable-codex-cloaking turns cloaking off.
func codexAPIKeyOptsIntoCloaking(cfg *config.Config, auth *cliproxyauth.Auth) bool {
	if auth != nil && len(auth.Attributes) > 0 {
		if val, ok := auth.Attributes[cliproxyauth.AttributeCodexDisableCloaking]; ok {
			if parsed, errParse := strconv.ParseBool(strings.TrimSpace(val)); errParse == nil {
				return !parsed
			}
		}
	}
	if entry := resolveCodexKeyConfig(cfg, auth); entry != nil && entry.DisableCodexCloaking != nil {
		return !*entry.DisableCodexCloaking
	}
	return false
}
