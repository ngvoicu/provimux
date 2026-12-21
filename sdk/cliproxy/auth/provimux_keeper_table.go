package auth

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	session "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
)

// keeperAuthority is one authority for every protocol's rows: a change to the
// configuration or to any pinned provider's executor clears the whole table.
type keeperAuthority struct {
	Config, Claude, Codex, Gemini, Compat uint64
}

type keeperKey struct {
	Caller, Model, Protocol string
	Identity                session.KeeperIdentity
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

// keeperRow holds an ordinary answer eligible for keeper pinning.
// All fields except idleSince are immutable once published; idleSince is
// guarded exclusively by keeperAnswerTable.mu.
type keeperRow struct {
	winner    KeeperWinner
	terms     keeperpin.Terms
	signer    string
	workspace string
	billing   string // the account's billing_mode when the answer was recorded, "" unknown
	idleSince time.Time
}

const keeperCapacity = 4096

// keeperAnswerTable owns the live keeper rows and in-flight turn reservations.
// Lock ownership and ordering:
//   - configGeneration is guarded by Manager.mu.
//   - authority, rows, pending, overflow, keeperRow.idleSince, and
//     KeeperTurn.overflow are guarded exclusively by mu.
//   - When acquired together with other locks, the order is:
//     Manager.configCooldownMu -> Manager.mu -> session thread-owner lock -> mu.
type keeperAnswerTable struct {
	configGeneration uint64 // guarded by Manager.mu
	compatRevision   uint64 // all dynamic compat keys, guarded by Manager.mu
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
	return keeperAuthority{
		Config: m.keeperAnswers.configGeneration,
		Claude: m.executorRevisions["claude"],
		Codex:  m.executorRevisions["codex"],
		Gemini: m.executorRevisions["gemini"],
		Compat: m.keeperAnswers.compatRevision,
	}
}

func (t *keeperAnswerTable) syncAuthority(authority keeperAuthority) {
	if t.authority != authority {
		t.rows = nil
		t.pending = nil
		t.overflow = 0
		t.authority = authority
	}
}

// liveRow returns the current row for turn if the table's authority still
// matches, the row is live at now, and match accepts it. configSnapshot is
// sampled under t.mu so a TTL reduction cannot race past a stale snapshot.
func (t *keeperAnswerTable) liveRow(turn *KeeperTurn, configSnapshot func() *internalconfig.Config, match func(*keeperRow) bool) *keeperRow {
	t.mu.Lock()
	defer t.mu.Unlock()
	row := t.rows[turn.key]
	if t.authority != turn.authority || !keeperLive(row, configSnapshot(), time.Now()) || !match(row) {
		return nil
	}
	return row
}

// admitRow performs the final table-side admission check under t.mu after the
// caller has already validated credential, model, billing, and thread-owner
// state. onAdmit runs while t.mu is held only when admission succeeds.
func (t *keeperAnswerTable) admitRow(turn *KeeperTurn, row *keeperRow, configSnapshot func() *internalconfig.Config, ctx context.Context, onAdmit func()) bool {
	t.mu.Lock()
	defer t.mu.Unlock()
	if t.authority != turn.authority || t.overflow != 0 || t.rows[turn.key] != row || !keeperLive(row, configSnapshot(), time.Now()) || ctx.Err() != nil {
		return false
	}
	for pending := range t.pending {
		if pending.key.conflicts(turn.key) {
			return false
		}
	}
	if onAdmit != nil {
		onAdmit()
	}
	return true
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
	book.rows[t.key] = &keeperRow{
		winner:    snapshot,
		terms:     winner.Wire.Terms,
		signer:    winner.Wire.Signer,
		workspace: winner.Wire.Workspace,
		billing:   billing,
		idleSince: now,
	}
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
	return &KeeperWinner{
		AuthID:    auth.ID,
		Provider:  keeperProvider(auth),
		Epoch:     auth.RegistrationEpoch,
		Version:   auth.CredentialVersion,
		Marker:    statement.Provimux.Account,
		Model:     statement.Provimux.ModelSent,
		Entry:     statement.Provimux.Entry,
		Wire:      attempt.Wire,
		Authority: authority,
	}
}
