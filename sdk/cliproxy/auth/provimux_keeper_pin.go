package auth

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/MoeForge/moego/ojson"
	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	executor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	session "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
)

// keeperAuthority is one authority for every protocol's rows: a change to the
// configuration or to any pinned provider's executor clears the whole table.
type keeperAuthority struct {
	Config, Claude, Codex, Gemini uint64
}

type keeperKey struct {
	Caller, Model, Protocol string
	Identity                session.KeeperIdentity
}

// keeperProtocol is what differs between the protocols a keeper pins
// (keeper-pin.md, "Responses").
type keeperProtocol struct {
	// providers maps each executor and scheduling provider whose credentials
	// the protocol pins to its vouch, which refuses, before anything is
	// prepared, a credential whose sends could take another path than the one
	// its wire proof covers.
	providers map[string]func(*Auth) bool
	// defaultRetention is what a quote without cache asserts on the wire.
	defaultRetention string
	// previous reads the continuation a request asks for; ok is false where a
	// pin cannot follow it.
	previous func(payload []byte) (id string, ok bool)
	// statesBilling: the answer's headers can state the account's billing
	// (Anthropic's). An OpenAI answer states none, so its rows and receipts
	// keep billing unknown and the billing comparison always admits.
	statesBilling bool
}

var keeperProtocols = map[string]keeperProtocol{
	keeperpin.Messages: {
		providers:        map[string]func(*Auth) bool{"claude": func(*Auth) bool { return true }},
		defaultRetention: "5m",
		previous: func(payload []byte) (string, bool) {
			return ojson.GetBytesNoCopy(payload, "thread.previous_message_id").String(), true
		},
		statesBilling: true,
	},
	// The Codex HTTP executor drops previous_response_id from the wire, and the
	// Gemini API has no continuation, so a pin cannot prove the one it asks for.
	keeperpin.Responses: {providers: map[string]func(*Auth) bool{"codex": keeperCodexHTTP, "gemini": keeperGeminiAPIKey},
		previous: func(payload []byte) (string, bool) {
			return "", !ojson.GetBytesNoCopy(payload, "previous_response_id").Exists()
		},
	},
}

// keeperCodexHTTP accepts a Codex credential whose sends take plain HTTP to the
// one endpoint its wire proof covers, with no WebSocket upgrade: an OpenAI API
// key to OpenAI's own API, or a ChatGPT login (not SIWC, which sends to that
// API) to the Codex backend with its workspace known.
func keeperCodexHTTP(a *Auth) bool {
	websockets, _ := a.BoolOption("websockets")
	httpToWebsockets, _ := a.BoolOption(AttributeHTTPToWebsockets)
	if websockets || httpToWebsockets {
		return false
	}
	key := strings.TrimSpace(a.Attributes[AttributeAPIKey])
	baseURL := strings.TrimSuffix(strings.TrimSpace(a.Attributes["base_url"]), "/")
	switch a.AuthKind() {
	case AuthKindAPIKey:
		return key != "" && baseURL == "https://api.openai.com/v1"
	case AuthKindOAuth:
		workspace, _ := a.Metadata["account_id"].(string)
		return key == "" && !IsCodexUseSIWC(a) && strings.TrimSpace(workspace) != "" &&
			(baseURL == "" || baseURL == "https://chatgpt.com/backend-api/codex")
	}
	return false
}

// keeperGeminiAPIKey accepts a Gemini API key whose sends go to Google's own
// Gemini API, the one host its wire proof covers: not a key to another base
// URL (a relay or a proxy), and not the Interactions provider's.
func keeperGeminiAPIKey(a *Auth) bool {
	for key := range a.Attributes {
		if strings.HasPrefix(key, "header:") {
			return false
		}
	}
	baseURL := strings.TrimSuffix(strings.TrimSpace(a.Attributes["base_url"]), "/")
	return strings.EqualFold(strings.TrimSpace(a.Provider), "gemini") && a.AuthKind() == AuthKindAPIKey &&
		strings.TrimSpace(a.Attributes[AttributeAPIKey]) != "" &&
		(baseURL == "" || baseURL == "https://generativelanguage.googleapis.com")
}

// keeperProvider is the executor and scheduling provider of a's sends.
func keeperProvider(a *Auth) string {
	return canonicalSchedulingProvider(executorKeyFromAuth(a))
}

// keeperPinnable reports whether a's sends of protocol can carry a pin to
// provider: a credential of that provider, one the protocol pins, that no
// plugin made or changed and that the protocol vouches for. It reads only the
// credential, so a model list states it per account.
func keeperPinnable(hooks *provimuxEntryHooks, protocol keeperProtocol, provider string, a *Auth) bool {
	vouch, pinned := protocol.providers[provider]
	return pinned && hooks != nil && a != nil && keeperProvider(a) == provider && hooks.vouch(a) && vouch(a)
}

// AuthSupportsKeeperPin reports whether a keeper can pin protocol to a, as the
// protocol-3 model list advertises it on a's account row.
func (m *Manager) AuthSupportsKeeperPin(a *Auth, protocol string) bool {
	spec, known := keeperProtocols[protocol]
	return m != nil && known && a != nil && logging.ProvimuxAnsweredBy() &&
		keeperPinnable(provimuxAnswerEntry.Load(), spec, keeperProvider(a), a)
}

// KeeperWinner is the private statement of the attempt supplying an answer.
// Provider is the executor and scheduling provider of the credential that
// answered: a pin goes to that provider's executor or nowhere.
type KeeperWinner struct {
	AuthID, Provider, Marker, Model, Entry string
	Epoch, Version                         uint64
	Wire                                   *keeperpin.Wire
	Authority                              keeperAuthority
}

type keeperRow struct {
	winner    KeeperWinner
	terms     keeperpin.Terms
	signer    string
	workspace string
	billing   string // the account's billing_mode when the answer was recorded, "" unknown
	idleSince time.Time
}

const keeperCapacity = 4096

type keeperAnswerTable struct {
	configGeneration uint64 // guarded by Manager.mu
	mu               sync.Mutex
	authority        keeperAuthority
	rows             map[keeperKey]*keeperRow
	pending          map[*KeeperTurn]struct{}
	overflow         int
}

// KeeperTurn owns a reservation from the first terminal candidate sent on an
// ordinary stream to its termination. Each overlapping stream owns its own.
type KeeperTurn struct {
	manager   *Manager
	key       keeperKey
	authority keeperAuthority
	winner    atomic.Pointer[KeeperWinner]
	overflow  bool // owned under keeperAnswerTable.mu
}

// ProvimuxKeeperTurn takes the identity and authority before model rewriting
// or plugins can supply any request options or replace the answer.
func (m *Manager) ProvimuxKeeperTurn(caller, model, protocol string, identity session.KeeperIdentity, valid bool) *KeeperTurn {
	if _, known := keeperProtocols[protocol]; m == nil || caller == "" || model == "" || !known || !logging.ProvimuxAnsweredBy() {
		return nil
	}
	if !valid {
		identity = session.KeeperIdentity{}
	}
	m.mu.RLock()
	authority := m.keeperAuthorityLocked()
	m.mu.RUnlock()
	return &KeeperTurn{manager: m, key: keeperKey{Caller: caller, Model: strings.Clone(model), Protocol: protocol, Identity: identity}, authority: authority}
}

func (m *Manager) keeperAuthorityLocked() keeperAuthority {
	return keeperAuthority{Config: m.keeperAnswers.configGeneration, Claude: m.executorRevisions["claude"], Codex: m.executorRevisions["codex"],
		Gemini: m.executorRevisions["gemini"]}
}

func (t *keeperAnswerTable) syncAuthority(authority keeperAuthority) {
	if t.authority != authority {
		t.rows = nil
		t.pending = nil
		t.overflow = 0
		t.authority = authority
	}
}

// conflicts ignores the protocol: an ambiguous answer on either protocol
// clears every row of the conversation it could have superseded.
func (k keeperKey) conflicts(other keeperKey) bool {
	return k.Caller == other.Caller && k.Model == other.Model &&
		(k.Identity.Session == "" || other.Identity.Session == "" || k.Identity == other.Identity)
}

func (t *KeeperTurn) Pending() {
	if t == nil {
		return
	}
	m := t.manager
	m.mu.RLock()
	defer m.mu.RUnlock()
	book := &m.keeperAnswers
	book.mu.Lock()
	defer book.mu.Unlock()
	book.syncAuthority(m.keeperAuthorityLocked())
	if book.authority != t.authority {
		return
	}
	if _, already := book.pending[t]; already || t.overflow {
		return
	}
	if len(book.pending) >= keeperCapacity {
		t.overflow = true
		book.overflow++
		return
	}
	if book.pending == nil {
		book.pending = make(map[*KeeperTurn]struct{})
	}
	book.pending[t] = struct{}{}
}

func (t *KeeperTurn) Finish(success bool) {
	if t == nil {
		return
	}
	m := t.manager
	m.mu.RLock()
	defer m.mu.RUnlock()
	book := &m.keeperAnswers
	book.mu.Lock()
	defer book.mu.Unlock()
	book.syncAuthority(m.keeperAuthorityLocked())
	if t.authority != book.authority {
		return
	}
	if t.overflow {
		book.overflow--
		t.overflow = false
	}
	delete(book.pending, t)
	if !success {
		return
	}
	winner := t.winner.Load()
	if t.key.Identity.Session == "" || winner == nil || winner.Authority != t.authority || !winner.Wire.ValidTerminal.Load() {
		for key := range book.rows {
			if t.key.conflicts(key) {
				delete(book.rows, key)
			}
		}
		return
	}
	if book.rows == nil {
		book.rows = make(map[keeperKey]*keeperRow)
	}
	now := time.Now()
	if len(book.rows) >= keeperCapacity && book.rows[t.key] == nil {
		var oldestKey keeperKey
		var oldest *keeperRow
		for key, row := range book.rows {
			if oldest == nil || row.idleSince.Before(oldest.idleSince) {
				oldest, oldestKey = row, key
			}
		}
		delete(book.rows, oldestKey)
	}
	snapshot := *winner
	snapshot.Wire = nil
	// The ordinary answer has settled by now, so the table holds the billing it stated.
	billing := ""
	if live := m.auths[winner.AuthID]; live != nil {
		billing = m.provimuxBillingLatest(live, provimuxBillingName(winner.AuthID, t.key.Model))
	}
	book.rows[t.key] = &keeperRow{winner: snapshot, terms: winner.Wire.Terms, signer: winner.Wire.Signer, workspace: winner.Wire.Workspace, billing: billing, idleSince: now}
}

// keeperBillingChanged reports whether the account now bills differently than it
// did for the row's answer: a credits flip already observed on another answer.
// Unknown on either side is no evidence of a change.
func (m *Manager) keeperBillingChanged(row *keeperRow, latest *Auth, model string) bool {
	if row.billing == "" {
		return false
	}
	now := m.provimuxBillingLatest(latest, provimuxBillingName(latest.ID, model))
	return now != "" && now != row.billing
}

func (t *KeeperTurn) SetWinner(winner *KeeperWinner) {
	if t != nil {
		t.winner.Store(winner)
	}
}

// keeperLive reports whether a record still admits a pin at now. A record lives
// the effective affinity TTL after its last ordinary answer or successful pin,
// or the cache lifetime its own request stated where that is longer: a cache
// the provider still holds can still need its keeper request. A retention that
// is no duration ("in_memory", none) leaves the affinity TTL alone.
func keeperLive(row *keeperRow, cfg *internalconfig.Config, now time.Time) bool {
	if row == nil {
		return false
	}
	ttl := keeperAffinityTTL(cfg)
	if stated, err := time.ParseDuration(row.terms.Retention); err == nil && stated > ttl {
		ttl = stated
	}
	return now.Before(row.idleSince.Add(ttl))
}

// keeperAffinityTTL is the service's effective session-affinity TTL, applied
// whether or not affinity selection runs: one hour unless configured, with a
// one-second floor.
func keeperAffinityTTL(cfg *internalconfig.Config) time.Duration {
	if cfg != nil {
		if parsed, err := time.ParseDuration(strings.TrimSpace(cfg.Routing.SessionAffinityTTL)); err == nil && parsed > 0 {
			return max(time.Second, parsed)
		}
	}
	return time.Hour
}

func (t *KeeperTurn) touch(row *keeperRow) {
	m := t.manager
	m.mu.RLock()
	defer m.mu.RUnlock()
	book := &m.keeperAnswers
	book.mu.Lock()
	defer book.mu.Unlock()
	book.syncAuthority(m.keeperAuthorityLocked())
	now := time.Now()
	if t.authority == book.authority && book.rows[t.key] == row && keeperLive(row, m.runtimeConfigSnapshot(), now) {
		row.idleSince = now
	}
}

// ProvimuxKeeperAgeForTest moves every keeper record of m d into the past, as if
// d had passed since its last ordinary answer or pin. For tests only: the tests
// of other packages that go through a real request need it, as admission takes
// its own time.
func ProvimuxKeeperAgeForTest(m *Manager, d time.Duration) {
	book := &m.keeperAnswers
	book.mu.Lock()
	defer book.mu.Unlock()
	for _, row := range book.rows {
		row.idleSince = row.idleSince.Add(-d)
	}
}

type keeperAttemptAuthorityKey struct{}

func (m *Manager) withKeeperObservation(ctx context.Context) context.Context {
	if !keeperpin.Observing(ctx) || keeperpin.Guarded(ctx) {
		return ctx
	}
	m.mu.RLock()
	authority := m.keeperAuthorityLocked()
	m.mu.RUnlock()
	ctx = context.WithValue(ctx, keeperAttemptAuthorityKey{}, authority)
	return keeperpin.WithAttempt(ctx, &keeperpin.Attempt{})
}

func keeperWinner(ctx context.Context, auth *Auth, statement logging.AuthStatement) *KeeperWinner {
	attempt := keeperpin.CurrentAttempt(ctx)
	if auth == nil || attempt == nil || attempt.Wire == nil || statement.Provimux.Account == "" || statement.Provimux.Entry == "" ||
		statement.Provimux.ModelSent != attempt.Wire.Model {
		return nil
	}
	authority, ok := ctx.Value(keeperAttemptAuthorityKey{}).(keeperAuthority)
	if !ok {
		return nil
	}
	return &KeeperWinner{AuthID: auth.ID, Provider: keeperProvider(auth), Epoch: auth.RegistrationEpoch, Version: auth.CredentialVersion,
		Marker: statement.Provimux.Account, Model: statement.Provimux.ModelSent, Entry: statement.Provimux.Entry,
		Wire: attempt.Wire, Authority: authority}
}

// KeeperResult is one prepared native execution. Finish records confirmed
// delivery and touches only the exact live row reserved by this request.
type KeeperResult struct {
	Response  executor.Response
	Stream    *executor.StreamResult
	Statement logging.AuthStatement
	Winner    *KeeperWinner
	Billing   *string // the billing_mode the answer's own headers state, nil when they state none
	Finish    func()
}

// keeperAnswerBilling reads the billing_mode a keeper answer's headers state and
// records it as the account's latest. A flip that happened upstream during idle
// shows first here, and the next keeper send compares against it. The headers
// arrive with the answer's status, so a refresh capped at max_tokens counts too.
func (m *Manager) keeperAnswerBilling(auth *Auth, headers http.Header, model string) *string {
	hooks := m.provimuxUsage.Load()
	if hooks == nil || hooks.BillingMode == nil || auth == nil {
		return nil
	}
	mode, known := hooks.BillingMode(auth, headers.Get("Anthropic-Ratelimit-Unified-Status"), headers.Get("Anthropic-Ratelimit-Unified-Overage-Status"))
	if !known || !validProvimuxBillingMode(mode) {
		return nil
	}
	m.recordProvimuxBillingMode(provimuxBillingGeneration(auth), provimuxBillingName(auth.ID, model), mode)
	return &mode
}

// keeperCandidate reads the current authority and selector view under
// Manager.mu: credential id, still of provider, and that provider's executor.
func (m *Manager) keeperCandidate(ctx context.Context, protocol keeperProtocol, provider string, authority keeperAuthority, id, model string, opts executor.Options) (*Auth, ProviderExecutor, bool) {
	if !logging.ProvimuxAnsweredBy() || m.keeperAuthorityLocked() != authority || m.HomeEnabled() {
		return nil, nil, false
	}
	a := m.auths[id]
	exec, found := m.executorLocked(provider)
	hooks := provimuxAnswerEntry.Load()
	if !found || hooks == nil || hooks.kind(exec) != provider || !keeperPinnable(hooks, protocol, provider, a) ||
		m.provimuxForeignTookPart(a, exec) || isAuthDisabled(a) ||
		!authSelectionEligibilityForRequest(ctx, opts).allows(a, model) || authWeight(a) <= 0 ||
		slices.Contains(homeExcludedAuthIDsFromMetadata(opts.Metadata), id) ||
		!m.authSupportsRouteModel(registry.GetGlobalRegistry(), a, model) {
		return nil, nil, false
	}
	_, available, err := m.availableAuthsForSelector(ctx, m.selector, []*Auth{a}, provider, model, time.Now(), false, opts.Headers)
	if err != nil || len(available) != 1 || hasLiveQuotaCooldown(a, m.selectionModelKeyForAuth(a, model), time.Now()) {
		return nil, nil, false
	}
	return a, exec, true
}

func keeperCredentialMatches(a *Auth, row *keeperRow) bool {
	return a != nil && a.ID == row.winner.AuthID && a.RegistrationEpoch == row.winner.Epoch &&
		a.ProvimuxAccountMarker() == row.winner.Marker &&
		(!strings.HasPrefix(row.winner.Marker, "s.") || a.CredentialVersion == row.winner.Version)
}

func keeperQuoteMatches(protocol keeperProtocol, row *keeperRow, quote keeperpin.Quote, terms keeperpin.Terms) bool {
	if row.winner.Marker != quote.Marker || row.winner.Entry != quote.Entry {
		return false
	}
	ordinary := row.terms
	if ordinary.Retention != terms.Retention || ordinary.Tier != terms.Tier || ordinary.Scope != terms.Scope || ordinary.Key != terms.Key {
		return false
	}
	if quote.Cache == "" && protocol.defaultRetention != "" {
		return terms.Retention == protocol.defaultRetention && !terms.Explicit && !ordinary.Explicit
	}
	return terms.Retention == quote.Cache
}

// ExecuteKeeper has no selector, router, plugin, Home or retry branch. The
// native executor of the turn's protocol prepares the real request and commits
// admission only at the private transport boundary.
func (m *Manager) ExecuteKeeper(ctx context.Context, turn *KeeperTurn, providers []string, req executor.Request, opts executor.Options, quote keeperpin.Quote, released func()) (out KeeperResult, err error) {
	if m == nil || turn == nil || turn.key.Identity.Session == "" || m.HomeEnabled() {
		return out, keeperpin.ErrRefused
	}
	protocol := keeperProtocols[turn.key.Protocol]
	book := &m.keeperAnswers
	book.mu.Lock()
	row := book.rows[turn.key]
	if book.authority != turn.authority || !keeperLive(row, m.runtimeConfigSnapshot(), time.Now()) || !keeperQuoteMatches(protocol, row, quote, row.terms) {
		book.mu.Unlock()
		return out, keeperpin.ErrRefused
	}
	book.mu.Unlock()
	// The pin goes to the provider that answered, while the route still has it.
	provider := row.winner.Provider
	if !slices.Contains(m.normalizeProviders(providers), provider) {
		return out, keeperpin.ErrRefused
	}

	original := req
	previous, followable := protocol.previous(original.Payload)
	if !followable {
		return out, keeperpin.ErrRefused
	}
	originalPin := pinnedAuthIDFromMetadata(opts.Metadata)
	// Resolve each continuation source separately before introducing any pin.
	checkOwners := func() bool {
		lookup := opts
		lookup.Metadata = cloneRequestMetadata(opts.Metadata)
		delete(lookup.Metadata, executor.PinnedAuthMetadataKey)
		unverified := false
		generic, errGeneric := m.withContinuationAuthUsing(ctx, providers, original, lookup, func(provider string) (ProviderExecutor, bool) {
			native, ok := m.Executor(provider)
			switch native.(type) {
			case interface {
				ContinuationAuth(context.Context, executor.Request, executor.Options) (string, error)
			}, interface {
				ContinuationAuth(executor.Request, executor.Options) string
			}:
				hooks := provimuxAnswerEntry.Load()
				if hooks == nil || !hooks.own(native) {
					unverified = true
					return nil, false
				}
			}
			return native, ok
		})
		thread, found, errThread := withClaudeThreadAuth(ctx, providers, original, lookup)
		for _, owner := range []string{originalPin, pinnedAuthIDFromMetadata(generic.Metadata), pinnedAuthIDFromMetadata(thread.Metadata)} {
			if owner != "" && owner != row.winner.AuthID {
				return false
			}
		}
		if unverified || errGeneric != nil || errThread != nil || (previous != "" && !found) {
			return false
		}
		_, continuation, errContinuation := m.withAntigravityContinuationAuth(ctx, providers, original, thread)
		owner := pinnedAuthIDFromMetadata(continuation.Metadata)
		return errContinuation == nil && (owner == "" || owner == row.winner.AuthID)
	}
	if !checkOwners() {
		return out, keeperpin.ErrRefused
	}
	routeModel := req.Model
	m.mu.RLock()
	current, native, ok := m.keeperCandidate(ctx, protocol, provider, turn.authority, row.winner.AuthID, routeModel, opts)
	if ok {
		current = current.Clone()
	}
	m.mu.RUnlock()
	if !ok || !keeperCredentialMatches(current, row) {
		return out, keeperpin.ErrRefused
	}
	execCtx := m.WithAuthTransport(ctx, current)
	execCtx = contextWithRequestedModelAlias(execCtx, opts, routeModel)
	prepared, errPrepare := m.prepareRequestAuthAtVersion(execCtx, native, current, current.RegistrationEpoch, current.CredentialVersion)
	if errPrepare != nil || !keeperCredentialMatches(prepared, row) {
		return out, keeperpin.ErrRefused
	}
	models, pooled, alias, routing := m.executionModelCandidatesWithAliasAt(prepared, routeModel, false)
	if pooled || len(models) != 1 || len(m.filterExecutionModelsForRequest(execCtx, prepared, routeModel, models, false, opts.Headers)) != 1 {
		return out, keeperpin.ErrRefused
	}
	model := models[0]
	req.Model = model
	req = attachResolvedExecutionModelInfo(routing, req, prepared, routeModel, model, false)
	opts.Metadata = ensureCanonicalSessionMetadata(opts.Metadata, opts.Headers, opts.OriginalRequest)
	opts.Metadata[executor.PinnedAuthMetadataKey] = prepared.ID
	publishSelectedAuthMetadata(opts.Metadata, prepared)
	resultModel := m.stateModelForExecution(prepared, routeModel, model, false)
	attempt := &keeperpin.Attempt{}
	execCtx = keeperpin.WithAttempt(execCtx, attempt)
	execCtx = m.newUpstreamAttemptContext(execCtx)
	execCtx = context.WithValue(execCtx, keeperAttemptAuthorityKey{}, turn.authority)
	execCtx = withUpstreamAttemptProvider(syncMetadataSessionToContext(execCtx, opts.Metadata), provider)

	var admitted bool
	var sequence uint64
	attempt.Admit = func(wire *keeperpin.Wire) bool {
		if admitted || wire.Previous != previous || wire.Model != row.winner.Model || wire.Signer != row.signer || wire.Workspace != row.workspace ||
			!keeperQuoteMatches(protocol, row, quote, wire.Terms) || !checkOwners() {
			return false
		}
		entry := provimuxAnswerEntry.Load().entry(m.ProvimuxCatalog(), prepared, executor.ProvimuxSentRequest{
			Scheme: "https", Host: wire.Host, Signer: wire.Signer, Model: wire.Model,
		})
		if entry != quote.Entry {
			return false
		}
		m.configCooldownMu.Lock()
		defer m.configCooldownMu.Unlock()
		m.mu.RLock()
		defer m.mu.RUnlock()
		latest, _, eligible := m.keeperCandidate(execCtx, protocol, provider, turn.authority, prepared.ID, routeModel, opts)
		if !eligible || !keeperCredentialMatches(latest, row) || latest.CredentialVersion != prepared.CredentialVersion ||
			latest.Generation != prepared.Generation || m.keeperBillingChanged(row, latest, turn.key.Model) {
			return false
		}
		nowModels, nowPooled, _, nowRouting := m.executionModelCandidatesWithAliasAt(latest, routeModel, false)
		if nowPooled || !slices.Equal(nowModels, models) || nowRouting != routing ||
			len(m.filterExecutionModelsForRequest(execCtx, latest, routeModel, models, false, opts.Headers)) != 1 {
			return false
		}
		return session.ProvimuxWithClaudeThreadOwner(turn.key.Caller, previous, prepared.ID, func() bool {
			book.mu.Lock()
			defer book.mu.Unlock()
			if book.authority != turn.authority || book.overflow != 0 || book.rows[turn.key] != row || !keeperLive(row, m.runtimeConfigSnapshot(), time.Now()) || execCtx.Err() != nil {
				return false
			}
			for pending := range book.pending {
				if pending.key.conflicts(turn.key) {
					return false
				}
			}
			admitted = true
			sequence = m.nextExecutionSeq()
			return true
		})
	}
	attempt.Released = released
	execCtx = m.provimuxDispatch(execCtx, prepared, native, req.Model)

	if opts.Stream {
		out.Stream, err = native.ExecuteStream(execCtx, prepared, req, opts)
	} else {
		out.Response, err = native.Execute(execCtx, prepared, req, opts)
	}
	if !admitted {
		executor.ProvimuxFinishDispatch(execCtx, false)
		return KeeperResult{}, keeperpin.ErrRefused
	}
	if err != nil || !opts.Stream {
		executor.ProvimuxFinishDispatch(execCtx, err == nil && execCtx.Err() == nil && !out.Response.Incomplete)
		err = markUpstreamExecutionAttemptFromContext(execCtx, err)
		if execCtx.Err() != nil {
			m.recordCanceledUpstreamCooldown(execCtx, prepared, provider, resultModel, routeModel, opts, err, false, sequence)
			return KeeperResult{}, execCtx.Err()
		}
		result := Result{AuthID: prepared.ID, Provider: provider, Model: resultModel, RouteModel: routeModel,
			Options: opts, AccessToken: authAccessTokenForRequest(execCtx, prepared, opts.Headers), RefreshToken: authRefreshToken(prepared),
			CredentialVersion: prepared.CredentialVersion, RegistrationEpoch: prepared.RegistrationEpoch, ExecutionSeq: sequence,
			Success: err == nil, CompletedResponse: err == nil && !out.Response.Incomplete && isCompletedExecutionPayload(out.Response.Payload)}
		if err != nil {
			result.Error = resultErrorFromError(err)
			result.RetryAfter = retryAfterFromError(err)
			result.CredentialScope = isCredentialScopedError(err)
			action, matched := matchRequestScopedErrorAction(prepared, err, m.requestScopedErrorConfig(execCtx))
			applyRequestScopedActionToResult(err, action, matched, &result)
		}
		m.MarkResult(execCtx, result)
		if err != nil {
			if errors.Is(err, keeperpin.ErrRefused) {
				return KeeperResult{}, &Error{Code: "invalid_upstream_response", Message: "keeper execution failed after admission"}
			}
			return KeeperResult{}, annotateTrustedRetryAfterByHint(err)
		}
	}
	if protocol.statesBilling {
		headers := out.Response.Headers
		if opts.Stream && out.Stream != nil {
			headers = out.Stream.Headers
		}
		out.Billing = m.keeperAnswerBilling(prepared, headers, turn.key.Model)
	}
	if opts.Stream {
		if out.Stream == nil || out.Stream.Chunks == nil {
			executor.ProvimuxFinishDispatch(execCtx, false)
			return KeeperResult{}, &Error{Code: "invalid_upstream_stream", Message: "missing keeper stream"}
		}
		out.Stream = m.wrapStreamResultWithCancel(execCtx, prepared, provider, resultModel, routeModel, out.Stream.Headers, nil, out.Stream.Chunks, alias, false, opts, sequence, nil, execCtx)
	} else {
		rewriteForceMappedResponse(&out.Response, alias)
		// An incomplete JSON answer settles unconfirmed, so it has no receipt.
		// That includes a Codex refresh capped by max_output_tokens: only a
		// streamed one can end capped and succeed. The Gemini executor reports
		// a capped answer complete, so its JSON refresh can succeed too.
		if out.Response.Incomplete {
			return KeeperResult{}, &Error{Code: "incomplete_upstream_response", Message: "incomplete keeper response"}
		}
	}
	opts.Metadata[executor.AnsweredAuthCallbackMetadataKey] = func(string, string, string) {}
	opts.Metadata[ProvimuxAnswerCallbackMetadataKey] = func(s logging.AuthStatement) { out.Statement = s }
	publishAnsweredAuthMetadata(execCtx, opts.Metadata, prepared)
	out.Winner = keeperWinner(execCtx, prepared, out.Statement)
	if out.Winner != nil && (out.Winner.Marker != quote.Marker || out.Winner.Entry != quote.Entry || out.Winner.Model != row.winner.Model) {
		out.Winner = nil
	}
	out.Finish = func() { turn.touch(row) }
	return out, nil
}
