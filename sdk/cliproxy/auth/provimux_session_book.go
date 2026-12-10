package auth

// This file calls the seam and exported names only.

import (
	"crypto/rand"
	"sort"
	"sync"
	"sync/atomic"
	"time"
	"weak"
)

// provimuxConversation is what owns a book entry: the binding key's parts as received, kept apart. Upstream joins
// them into one string with a delimiter a session may hold; the book never does. Since 8.1.10 upstream holds one
// binding per caller scope, so the scope is a part too.
type provimuxConversation struct {
	Scope    string
	Provider string
	Session  string
	ModelKey string
}

// ProvimuxSessionBookEntry is what the book knows of one conversation for one name. Readers get copies.
type ProvimuxSessionBookEntry struct {
	Scope       string    // the caller scope of upstream's binding ("" for a request without one)
	Provider    string    // the provider part of the binding key ("mixed" for a name served by several providers)
	Session     string    // the bounded session identity
	ModelKey    string    // the name without a thinking suffix
	Key         string    // upstream's key string, only ever handed to upstream's cache
	RouteModel  string    // the name as Pick received it
	Parent      string    // the parent conversation, for a sub-agent
	Socket      bool      // a turn of it came on a connection pinned to its login (a Codex WebSocket)
	Current     string    // the account the book last saw answer under the binding; "" when it has none
	Since       time.Time // when Current first answered in this stretch
	Previous    string    // the account that answered before Current, in this stretch
	PreviousAt  time.Time // when Previous stopped
	LastSuccess time.Time // the last successful answer under the binding
	Scopes      []string  // the caller scopes seen using it (at most provimuxSessionScopeLimit)
	LastTouched time.Time // the last answer of any account for it
	TTL         time.Duration
	PruneAt     time.Time // from then on the entry leaves once upstream holds no binding for it
	// Life numbers the binding the book holds now (design section 4.5): made at the answer after which the book
	// first holds it, dropped at its removal by anyone the book can see (a release, a failure upstream removes it
	// for, a new account or cache instance, the account registered again). 0: the book holds no binding of it.
	Life      uint64
	lifeCache weak.Pointer[SessionCache]
	// lifeReturned is the rule's return number under the binding's key when the life began (design section 15): a
	// return by the rule since then ends the life.
	lifeReturned uint64
	// lifeBorn is the incarnation of the binding the life is of (provimux_session_born.go): a binding of another
	// incarnation is another life, whoever removed the one before (a release by the management API included).
	lifeBorn uint64
}

func (e *ProvimuxSessionBookEntry) owner() provimuxConversation {
	return provimuxConversation{Scope: e.Scope, Provider: e.Provider, Session: e.Session, ModelKey: e.ModelKey}
}

func (e *ProvimuxSessionBookEntry) hasScope(scope string) bool {
	if scope == "" {
		return false
	}
	for _, s := range e.Scopes {
		if s == scope {
			return true
		}
	}
	return false
}

func (e *ProvimuxSessionBookEntry) addScope(scope string) {
	if scope == "" || e.hasScope(scope) {
		return
	}
	if len(e.Scopes) >= provimuxSessionScopeLimit {
		// The oldest key loses sight of it: the safe side of "who may".
		e.Scopes = append(e.Scopes[:0], e.Scopes[1:]...)
	}
	e.Scopes = append(e.Scopes, scope)
}

// clearBinding forgets the binding and its stretch: after a release, the next binding is a new conversation's.
func (e *ProvimuxSessionBookEntry) clearBinding() {
	e.Current, e.Since, e.Previous, e.PreviousAt, e.LastSuccess = "", time.Time{}, "", time.Time{}, time.Time{}
	e.Life, e.lifeCache = 0, weak.Pointer[SessionCache]{}
}

// ProvimuxSessionBook is the book of one manager. It observes the manager's results through AddHook while
// subscribed, never takes part in a selection, and holds its manager weakly: a manager nothing else holds is not kept
// alive by its book.
type ProvimuxSessionBook struct {
	NoopHook
	manager weak.Pointer[Manager]

	mu          sync.Mutex
	entries     map[provimuxConversation]*ProvimuxSessionBookEntry
	nextPrune   time.Time
	salt        [32]byte
	unsubscribe func()
	subscribed  atomic.Bool
	lives       uint64 // the last life number given; under mu

	releasedByClient atomic.Int64
}

// NewProvimuxSessionBook makes an empty book for m. It observes nothing until Subscribe.
func NewProvimuxSessionBook(m *Manager) *ProvimuxSessionBook {
	b := &ProvimuxSessionBook{entries: make(map[provimuxConversation]*ProvimuxSessionBookEntry)}
	if m != nil {
		b.manager = weak.Make(m)
	}
	// crypto/rand.Read never returns an error: it fills the buffer or ends the process.
	_, _ = rand.Read(b.salt[:])
	return b
}

// Manager is the manager the book observes, or nil once nothing else holds it.
func (b *ProvimuxSessionBook) Manager() *Manager {
	if b == nil {
		return nil
	}
	return b.manager.Value()
}

// Subscribe adds the book to its manager's result hooks. Idempotent.
func (b *ProvimuxSessionBook) Subscribe() {
	m := b.Manager()
	if m == nil {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.unsubscribe == nil {
		b.unsubscribe = m.AddHook(b)
		b.subscribed.Store(true)
	}
}

// Unsubscribe removes the book from its manager's hooks and forgets every entry: nothing is observed or kept.
func (b *ProvimuxSessionBook) Unsubscribe() {
	if b == nil {
		return
	}
	b.mu.Lock()
	unsubscribe := b.unsubscribe
	b.unsubscribe = nil
	b.subscribed.Store(false)
	b.entries = make(map[provimuxConversation]*ProvimuxSessionBookEntry)
	b.nextPrune = time.Time{}
	b.mu.Unlock()
	if unsubscribe != nil {
		unsubscribe()
	}
}

// Subscribed reports whether the book observes its manager's results now.
func (b *ProvimuxSessionBook) Subscribed() bool { return b != nil && b.subscribed.Load() }

// ReleasedByClient is the number of bindings client keys released since the book was made.
func (b *ProvimuxSessionBook) ReleasedByClient() int64 {
	if b == nil {
		return 0
	}
	return b.releasedByClient.Load()
}

// Entries returns a copy of every entry, in a stable order: for tests.
func (b *ProvimuxSessionBook) Entries() []ProvimuxSessionBookEntry {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]ProvimuxSessionBookEntry, 0, len(b.entries))
	for _, entry := range b.entries {
		copied := *entry
		copied.Scopes = append([]string(nil), entry.Scopes...)
		out = append(out, copied)
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Session != out[j].Session {
			return out[i].Session < out[j].Session
		}
		if out[i].ModelKey != out[j].ModelKey {
			return out[i].ModelKey < out[j].ModelKey
		}
		return out[i].Provider < out[j].Provider
	})
	return out
}
