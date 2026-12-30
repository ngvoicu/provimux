package auth

import (
	"cmp"
	"net/http"
	"strings"
	"time"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/modelconfig"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// Provimux: what api_key_model_capabilities.go calls.

// lookupOpenRouterModel is registry.LookupOpenRouterModel; tests replace it to observe lookups.
var lookupOpenRouterModel = registry.LookupOpenRouterModel

// withOpenRouterThinking gives a model served through an OpenAI-compatible entry that points at OpenRouter the
// reasoning efforts OpenRouter publishes for it, instead of the generic default levels. The catalog is read per
// request, so the levels apply as soon as it has loaded. Configured thinking still wins.
func withOpenRouterThinking(auth *Auth, info *registry.ModelInfo, upstreamModel string) *registry.ModelInfo {
	if info == nil || info.Thinking == nil || !strings.EqualFold(info.Type, "openai-compatibility") ||
		auth == nil || auth.Attributes == nil || !util.IsOpenRouterURL(auth.Attributes["base_url"]) {
		return info
	}
	model := strings.TrimSpace(thinking.ParseSuffix(strings.TrimSpace(upstreamModel)).ModelName)
	// The lookup also starts the catalog's refresh once it is stale, so it runs even when configured thinking wins.
	published, ok := lookupOpenRouterModel(auth.Attributes["provider_key"], model)
	if !ok || info.ExplicitThinking {
		return info
	}
	support := modelconfig.OpenRouterThinkingSupport(published.ReasoningEfforts)
	if support == nil {
		return info
	}
	clone := *info
	clone.Thinking = support
	return &clone
}

// UsesNativeLiveModels identifies the accounts where registration takes its
// routes from a native model list, without configured API-key model rows.
func (a *Auth) UsesNativeLiveModels(cfg *internalconfig.Config) bool {
	if a == nil {
		return false
	}
	switch strings.ToLower(strings.TrimSpace(a.Provider)) {
	case "claude":
		return a.AuthKind() == AuthKindOAuth
	case "gemini":
		if a.AuthKind() != AuthKindAPIKey || a.Attributes["fixed_models"] == "true" {
			return false
		}
		if host, ok := a.baseURLHost(); !ok || host != "" && host != "generativelanguage.googleapis.com" {
			return false
		}
		if cfg == nil || isNonConfigSourceAuth(a) {
			return true
		}
		entry := ResolveCatalogAPIKeyConfig(cfg.GeminiKey, a)
		return entry == nil || !entry.FixedModels && len(entry.Models) == 0
	}
	return false
}

// A credential can lose its route between selection and dispatch, including
// while refreshing a 401. Bind the latest private copy before each send so
// the executor cannot inherit another account's thinking settings.
func (m *Manager) bindRegisteredDispatch(req *cliproxyexecutor.Request, selected *Auth, routeModel string) error {
	return m.bindRegisteredAttempt(req, selected, selected, routeModel)
}

// The refresh result and the manager snapshot can differ if a login file is
// replaced again. Check both against the credential selected for the first send.
func (m *Manager) bindRegisteredAttempt(req *cliproxyexecutor.Request, selected, attempt *Auth, routeModel string) error {
	cfg := m.runtimeConfigSnapshot()
	if selected == nil {
		return nil
	}
	bind := selected.usesRegisteredDispatch(cfg)
	if !bind && req.Metadata[resolvedRouteModelInfoMetadataKey] == nil {
		return nil
	}
	var info *registry.ModelInfo
	current, found := m.GetByID(selected.ID)
	// StatusError can reflect a different model's cooldown. Check the same
	// bare model the selector uses, including its recovery deadline.
	if bind && found && current.usesRegisteredDispatch(cfg) &&
		sameDispatchCredential(selected, current) && sameDispatchCredential(selected, attempt) &&
		!current.RequiresSignIn && (current.Status == StatusActive || current.Status == StatusError) &&
		IsAuthAvailableForModel(current, req.Model, time.Now()) {
		info = lookupRegisteredModelCapability(current, routeModel, req.Model)
	}
	*req = withResolvedModelInfo(*req, resolvedRouteModelInfoMetadataKey, info)
	if info == nil {
		return wrapRequestStopError(&Error{Code: "model_unavailable", Message: "Credential or model route is no longer available", HTTPStatus: http.StatusConflict})
	}
	return nil
}

// A file update can retain the auth ID and registration epoch while changing
// the account. A stable identity appearing or disappearing also breaks continuity.
func sameDispatchCredential(selected, other *Auth) bool {
	if selected == other {
		return true
	}
	if other == nil || selected.ID != other.ID || selected.RegistrationEpoch != other.RegistrationEpoch ||
		selected.Provider != other.Provider || selected.AuthKind() != other.AuthKind() ||
		selected.Attributes[AttributeAPIKey] != other.Attributes[AttributeAPIKey] {
		return false
	}
	if selected.AuthKind() != AuthKindOAuth {
		return true
	}
	before, hadIdentity := ProvimuxAccountIdentity(selected)
	after, hasIdentity := ProvimuxAccountIdentity(other)
	if hadIdentity != hasIdentity || before != after {
		return false
	}
	if hadIdentity || !strings.EqualFold(strings.TrimSpace(selected.Provider), "google-ultra") {
		return true
	}
	// Ultra's public marker identifies the file. For dispatch, compare the
	// Google subject, falling back to email only on two legacy logins.
	oldSubject, newSubject := authMetadataString(selected, "account_id"), authMetadataString(other, "account_id")
	if oldSubject != "" || newSubject != "" {
		return oldSubject == newSubject
	}
	return strings.EqualFold(authMetadataString(selected, "email"), authMetadataString(other, "email"))
}

func (a *Auth) usesRegisteredDispatch(cfg *internalconfig.Config) bool {
	if cfg != nil && cfg.Home.Enabled {
		return false
	}
	if strings.EqualFold(strings.TrimSpace(a.Provider), "google-ultra") {
		return a.AuthKind() == AuthKindOAuth
	}
	return cfg != nil && cfg.Models.LiveListsOn() && a.UsesNativeLiveModels(cfg)
}

func lookupRegisteredModelCapability(auth *Auth, routeModel, upstreamModel string) *registry.ModelInfo {
	exact, fallback := PublishedModelCandidates(auth.Provider, routeModel)
	info := registry.GetGlobalRegistry().LookupClientModelInfo(auth.ID, exact, fallback)
	if info == nil || !strings.EqualFold(info.Type, strings.TrimSpace(auth.Provider)) {
		return nil
	}
	source := thinking.ParseSuffix(cmp.Or(info.SourceModelID, info.OAuthAliasSource, info.MetadataModelID, info.ID)).ModelName
	if !strings.EqualFold(source, thinking.ParseSuffix(upstreamModel).ModelName) {
		return nil
	}
	info.ID = source
	return info
}
