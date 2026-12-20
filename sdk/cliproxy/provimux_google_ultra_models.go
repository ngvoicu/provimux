package cliproxy

import (
	"slices"
	"strings"

	"github.com/MoeForge/moego/regexp"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/googleultra"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	sdkAuth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

func (s *Service) provimuxGoogleUltraModels(cfg *config.Config, auth *coreauth.Auth) []*ModelInfo {
	var catalog *readings.Catalog
	if s != nil && provimuxPublishedListsOn(cfg) {
		catalog, _ = s.ProvimuxReadings()
	}
	models, _ := provimuxUltraSelection(auth, catalog)
	return models
}

// The executor reads the attribute before metadata and appends the API version
// if absent. Only the native per-user endpoint can use the plan's entries.
func provimuxNativeUltra(auth *coreauth.Auth) bool {
	if auth == nil || !strings.EqualFold(strings.TrimSpace(auth.Provider), googleultra.ProviderID) ||
		auth.AuthKind() != coreauth.AuthKindOAuth || !provimuxVouches(auth) || provimuxOverridesTheWire(auth) {
		return false
	}
	base := strings.TrimSpace(auth.Attributes["base_url"])
	if base == "" {
		value, _ := auth.Metadata["base_url"].(string)
		base = strings.TrimSpace(value)
	}
	if base == "" {
		return true
	}
	base = strings.ToLower(strings.TrimRight(base, "/"))
	return base == googleultra.DefaultAPIBaseURL || base == googleultra.DefaultAPIBaseURL+"/"+googleultra.DefaultAPIVersion
}

// A validated selection is authoritative even when the plan has disappeared
// or has no eligible entries. Never fill holes from another Google product.
func provimuxUltraSelection(auth *coreauth.Auth, catalog *readings.Catalog) (models []*ModelInfo, published bool) {
	if catalog == nil || !provimuxNativeUltra(auth) {
		return sdkAuth.DefaultOAuthModels(googleultra.ProviderID), false
	}
	rows, _ := catalog.Readings(googleultra.SubscriptionType)
	for i := range rows {
		r := &rows[i]
		if r.Provider != googleultra.SubscriptionType || r.ListingOnly || r.Access == nil || *r.Access != "subscription" ||
			!slices.Contains(r.APIs, "interactions") || !provimuxUltraID.MatchString(r.Model) ||
			(r.Modalities.Output != nil && !slices.Equal(r.Modalities.Output, []string{"text"})) {
			continue
		}
		if resolved, ok := catalog.ResolveSent(r.Provider, r.Model); !ok || resolved != r || provimuxUltraCollision(rows, r) {
			continue
		}
		models = append(models, provimuxUltraModel(r))
	}
	return models, true
}

// Only bare Gemini IDs can enter the route namespace. Aliases, prefixes
// and thinking suffixes are interpreted later by the gateway.
var provimuxUltraID = regexp.MustCompile(`^gemini-[a-zA-Z0-9]+([.-][a-zA-Z0-9]+)*$`)

// ResolveSent is exact, but route matching also folds case. Check the other
// primary and variant names in this small plan before advertising a route.
func provimuxUltraCollision(rows []readings.Reading, r *readings.Reading) bool {
	for i := range rows {
		other := &rows[i]
		if other == r {
			continue
		}
		if strings.EqualFold(other.Model, r.Model) {
			return true
		}
		for _, variant := range other.Variants {
			if strings.EqualFold(variant, r.Model) {
				return true
			}
		}
	}
	return false
}

func provimuxUltraModel(r *readings.Reading) *ModelInfo {
	row := provimuxGapRowOf(r)
	output := row.outputLimit(row.Window)
	model := &ModelInfo{
		ID: r.Model, Object: "model", Type: googleultra.ProviderID, OwnedBy: "google",
		Name: "models/" + r.Model, DisplayName: row.Name,
		ContextLength: row.Window, InputTokenLimit: row.Window,
		MaxCompletionTokens: output, OutputTokenLimit: output,
		SupportedInputModalities:  slices.Clone(row.InputKinds),
		SupportedOutputModalities: slices.Clone(row.OutputKinds),
	}
	var levels []string
	for _, level := range r.EffortLevels {
		switch level {
		case "minimal", "low", "medium", "high", "xhigh":
			if !slices.Contains(levels, level) {
				levels = append(levels, level)
			}
		}
	}
	if len(levels) > 0 {
		model.Thinking = &registry.ThinkingSupport{Levels: levels}
	}
	// The channel lookup returns a deep clone. Retain executor capabilities
	// only, leaving unknown public fields and thinking budgets unset.
	if static := registry.LookupStaticModelInfoByChannel(r.Model, googleultra.ProviderID); static != nil && static.ID == r.Model {
		model.NativeCapabilities = static.NativeCapabilities
		model.SupportsDecisions = static.SupportsDecisions
		model.SupportConfigurationUpdate = static.SupportConfigurationUpdate
		model.SupportedGenerationMethods = static.SupportedGenerationMethods
		model.SupportsWebSearch = static.SupportsWebSearch
		model.Config = static.Config
	}
	return model
}
