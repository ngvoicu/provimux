package auth

import (
	"context"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/origin"
	"net/http"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// ProvimuxUsageHooks provide the service's held snapshot and the local usage sink.
type ProvimuxUsageHooks struct {
	Catalog     func() *readings.Catalog
	Location    *time.Location
	BillingMode func(*Auth, string, string) (string, bool)
	Publish     func(context.Context, executor.ProvimuxSettledUsage)
}

func (m *Manager) SetProvimuxUsageHooks(hooks *ProvimuxUsageHooks) {
	m.provimuxUsage.Store(hooks)
}

// ProvimuxCatalog returns the shared readings catalog held by the service, or nil.
func (m *Manager) ProvimuxCatalog() *readings.Catalog {
	if m == nil {
		return nil
	}
	if hooks := m.provimuxUsage.Load(); hooks != nil && hooks.Catalog != nil {
		return hooks.Catalog()
	}
	return nil
}

// withProvimuxRequest gives a request its logical ID while the service takes usage.
func (m *Manager) withProvimuxRequest(ctx context.Context) context.Context {
	if m.provimuxUsage.Load() == nil {
		return ctx
	}
	return executor.WithProvimuxRequest(ctx)
}

func (m *Manager) provimuxDispatch(ctx context.Context, auth *Auth, exec ProviderExecutor, model string) context.Context {
	hooks := m.provimuxUsage.Load()
	if hooks == nil || auth == nil {
		return ctx
	}
	bound := auth.Clone()
	capturedGen := provimuxBillingGeneration(bound)
	calledName, _ := ctx.Value(provimuxCalledNameKey{}).(string)
	cfg := executor.ProvimuxDispatch{
		At: time.Now().UTC(), Location: hooks.Location, Publish: hooks.Publish,
		AuthID: bound.ID, Account: bound.ProvimuxAccountMarker(), Model: model,
		Provider: bound.Provider, Kind: bound.AuthKind(), Host: bound.BaseURLHost(),
		CredentialVersion: bound.CredentialVersion, RegistrationEpoch: bound.RegistrationEpoch,
	}
	if hooks.Catalog != nil {
		cfg.Catalog = hooks.Catalog()
	}
	attribution := provimuxAnswerEntry.Load()
	if logging.ProvimuxAnsweredBy() && origin.ShippedGateway() && cfg.Account != "" && attribution != nil &&
		exec != nil && attribution.own(exec) && attribution.vouch(bound) && !m.provimuxForeignTookPart(bound, exec) && !provimuxOverriddenSigner(bound) {
		cfg.Attributed = true
		cfg.Executor = attribution.kind(exec)
		if cfg.Executor == "claude" {
			cfg.CredentialMatches = provimuxClaudeSigner(bound)
		}
		cfg.Resolve = func(sent executor.ProvimuxSentRequest) readings.Ref {
			ref := readings.Ref(attribution.entry(cfg.Catalog, bound, sent))
			if _, found := cfg.Catalog.Lookup(ref); !found {
				provider, _, ok := strings.Cut(string(ref), "/")
				if reading, linked := cfg.Catalog.ResolveSent(provider, sent.Model); ok && linked {
					return readings.Ref(reading.Provider + "/" + reading.Model)
				}
			}
			return ref
		}
		if hooks.BillingMode != nil {
			cfg.BillingMode = func(unified, overage string) (string, bool) {
				return hooks.BillingMode(bound, unified, overage)
			}
		}
		cfg.OnWinningAnswer = func(settled executor.ProvimuxSettledUsage) {
			if settled.Facts.BillingMode == nil {
				return
			}
			called := calledName
			if called == "" {
				called = strings.TrimSpace(settled.Record.Alias)
			}
			if called == "" {
				called = model
			}
			m.recordProvimuxBillingMode(capturedGen, provimuxBillingName(bound.ID, called), *settled.Facts.BillingMode)
		}
	}
	return executor.WithProvimuxDispatch(ctx, cfg)
}

func provimuxOverriddenSigner(auth *Auth) bool {
	for key, value := range auth.Attributes {
		name, found := strings.CutPrefix(key, "header:")
		if !found || strings.TrimSpace(value) == "" {
			continue
		}
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "authorization", "proxy-authorization", "x-api-key", "api-key", "x-goog-api-key":
			return true
		}
	}
	return false
}

// A dispatch whose final Claude header departed from its prepared credential
// cannot attribute the response to that account or generation.
func provimuxClaudeSigner(auth *Auth) func(http.Header) bool {
	token := auth.Attributes["api_key"]
	if token == "" {
		token, _ = auth.Metadata["access_token"].(string)
	}
	return func(header http.Header) bool {
		if token == "" {
			return false
		}
		var matches int
		for name, values := range header {
			switch strings.ToLower(name) {
			case "authorization":
				if len(values) != 1 || values[0] != "Bearer "+token {
					return false
				}
			case "x-api-key":
				if len(values) != 1 || values[0] != token {
					return false
				}
			default:
				continue
			}
			matches++
		}
		return matches == 1
	}
}
