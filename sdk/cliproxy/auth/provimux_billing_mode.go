package auth

import (
	"crypto/sha256"
	"strings"
	"sync"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/origin"
)

type provimuxBillingKey struct {
	authID string
	model  string
}

type provimuxBillingGen struct {
	authID            string
	credentialVersion uint64
	registrationEpoch uint64
	marker            string
	provider          string
	kind              string
	hasBearer         bool
	bearerSHA256      [32]byte
}

type provimuxBillingEntry struct {
	gen  provimuxBillingGen
	mode string
}

type provimuxBillingTable struct {
	mu      sync.Mutex
	entries map[provimuxBillingKey]provimuxBillingEntry
}

func provimuxBillingGeneration(auth *Auth) provimuxBillingGen {
	if auth == nil {
		return provimuxBillingGen{}
	}
	gen := provimuxBillingGen{
		authID:            auth.ID,
		credentialVersion: auth.CredentialVersion,
		registrationEpoch: auth.RegistrationEpoch,
		marker:            auth.ProvimuxAccountMarker(),
		provider:          strings.ToLower(strings.TrimSpace(auth.Provider)),
		kind:              auth.AuthKind(),
	}
	token := strings.TrimSpace(auth.Attributes["api_key"])
	if token == "" && auth.Metadata != nil {
		if access, ok := auth.Metadata["access_token"].(string); ok {
			token = strings.TrimSpace(access)
		}
	}
	if token != "" {
		gen.hasBearer = true
		gen.bearerSHA256 = sha256.Sum256([]byte(token))
	}
	return gen
}

func validProvimuxBillingMode(mode string) bool {
	return mode == "included" || mode == "usage_credits"
}

func (m *Manager) provimuxAuthAttributable(auth *Auth) bool {
	if m == nil || auth == nil || auth.Disabled || auth.Status == StatusDisabled {
		return false
	}
	if !logging.ProvimuxAnsweredBy() || !origin.ShippedGateway() {
		return false
	}
	if auth.ProvimuxAccountMarker() == "" || provimuxOverriddenSigner(auth) {
		return false
	}
	hooks := provimuxAnswerEntry.Load()
	if hooks == nil || !hooks.vouch(auth) {
		return false
	}
	if exec := m.provimuxServingExecutor(auth); exec != nil && m.provimuxForeignTookPart(auth, exec) {
		return false
	}
	return true
}

// ProvimuxBillingMode returns the latest affirmative billing_mode forecast
// ("included" or "usage_credits") for the given live credential generation and
// requested model, or nil when unknown or invalidated.
func (m *Manager) ProvimuxBillingMode(auth *Auth, model string) *string {
	model = strings.TrimSpace(model)
	if model == "" || !m.provimuxAuthAttributable(auth) {
		return nil
	}
	gen := provimuxBillingGeneration(auth)
	if gen.authID == "" || gen.marker == "" {
		return nil
	}
	m.mu.RLock()
	live := m.auths[gen.authID]
	var liveGen provimuxBillingGen
	liveOK := live != nil && !live.Disabled && live.Status != StatusDisabled
	if liveOK {
		liveGen = provimuxBillingGeneration(live)
	}
	m.mu.RUnlock()
	if !liveOK || liveGen != gen {
		m.purgeProvimuxBillingMode(gen.authID)
		return nil
	}
	if mode := m.provimuxBillingLatest(auth, model); mode != "" {
		return &mode
	}
	return nil
}

// provimuxBillingName is the name a billing observation for credential authID
// stands under: the answered record's name for called, else called itself.
// Answers record under it and keeper admission reads under it.
func provimuxBillingName(authID, called string) string {
	called = strings.TrimSpace(called)
	if hooks := provimuxAnsweredRecord.Load(); hooks != nil && called != "" {
		if name := hooks.name(authID, called); name != "" {
			return name
		}
	}
	return called
}

// provimuxBillingLatest returns the latest affirmative billing_mode recorded for
// auth's current credential generation and model, or "" when none is known. It
// takes only the billing table's own lock, so it may run under Manager.mu; the
// caller vouches that auth is the live credential.
func (m *Manager) provimuxBillingLatest(auth *Auth, model string) string {
	model = strings.TrimSpace(model)
	gen := provimuxBillingGeneration(auth)
	if m == nil || gen.authID == "" || gen.marker == "" || model == "" {
		return ""
	}
	key := provimuxBillingKey{authID: gen.authID, model: model}
	m.provimuxBilling.mu.Lock()
	defer m.provimuxBilling.mu.Unlock()
	entry, ok := m.provimuxBilling.entries[key]
	if !ok {
		return ""
	}
	if entry.gen != gen || !validProvimuxBillingMode(entry.mode) {
		delete(m.provimuxBilling.entries, key)
		return ""
	}
	return entry.mode
}

// recordProvimuxBillingMode applies an affirmative billing_mode observation
// from a confirmed winning answer only when the live credential still matches
// the generation captured at dispatch.
func (m *Manager) recordProvimuxBillingMode(gen provimuxBillingGen, model, mode string) {
	model = strings.TrimSpace(model)
	if m == nil || gen.authID == "" || gen.marker == "" || model == "" || !validProvimuxBillingMode(mode) {
		return
	}
	if !logging.ProvimuxAnsweredBy() || !origin.ShippedGateway() {
		return
	}
	m.mu.RLock()
	live := m.auths[gen.authID]
	var liveCopy *Auth
	if live != nil {
		liveCopy = live.Clone()
	}
	m.mu.RUnlock()
	if !m.provimuxAuthAttributable(liveCopy) || provimuxBillingGeneration(liveCopy) != gen {
		m.purgeProvimuxBillingMode(gen.authID)
		return
	}
	key := provimuxBillingKey{authID: gen.authID, model: model}
	m.provimuxBilling.mu.Lock()
	if m.provimuxBilling.entries == nil {
		m.provimuxBilling.entries = make(map[provimuxBillingKey]provimuxBillingEntry)
	}
	m.provimuxBilling.entries[key] = provimuxBillingEntry{gen: gen, mode: mode}
	m.provimuxBilling.mu.Unlock()
}

func (m *Manager) purgeProvimuxBillingMode(authID string) {
	if m == nil || authID == "" {
		return
	}
	m.provimuxBilling.mu.Lock()
	for key := range m.provimuxBilling.entries {
		if key.authID == authID {
			delete(m.provimuxBilling.entries, key)
		}
	}
	m.provimuxBilling.mu.Unlock()
}
