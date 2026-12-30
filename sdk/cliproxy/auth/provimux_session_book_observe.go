package auth

// This file calls the seam and exported names only.

import (
	"context"
	"strings"
	"time"
	"weak"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// OnResult notes an answer (session-route.md 3). A successful one: the caller scope that used the conversation, and,
// when upstream's cache holds the result's key bound to the account that answered, for that session, that account;
// a binding the book did not hold before starts a life. A result whose key the cache does not hold for its account
// (an answer in flight at a release, a transient failover that kept the binding, a stale result) notes the caller
// only, never a binding. A failed one for which upstream removes the binding right after the hooks ends that
// binding's life: the book learns it from the binding it finds next, which is of another incarnation
// (provimux_session_born.go), so it never predicts what upstream's OnResult does. Where session affinity does not run,
// the book stops observing and forgets what it held.
func (b *ProvimuxSessionBook) OnResult(ctx context.Context, res Result) {
	if keeperpin.Guarded(ctx) {
		return
	}
	if b == nil {
		return
	}
	affinity, mode := provimuxSeamAffinity(b.Manager())
	if mode != provimuxAffinityOn {
		b.Unsubscribe()
		return
	}
	if res.AuthID == "" {
		return
	}
	key, ok := provimuxSeamResultKey(res)
	if !ok {
		return
	}
	owner := provimuxConversation{Scope: key.Scope, Provider: key.Provider, Session: key.Session, ModelKey: key.ModelKey}
	binding, bound := provimuxSeamLookup(affinity, key.Key)
	holds := bound && binding.AuthID == res.AuthID && binding.Session == key.Session
	if !res.Success {
		return
	}
	scope := ""
	if res.Options.Metadata != nil {
		scope, _ = res.Options.Metadata[cliproxyexecutor.CallerScopeMetadataKey].(string)
		scope = strings.TrimSpace(scope)
	}
	if !holds && scope == "" {
		return
	}
	ttl := provimuxSeamTTL(affinity)
	now := provimuxSessionRouteNow()

	b.mu.Lock()
	defer b.mu.Unlock()
	b.pruneLocked(affinity, now)
	entry := b.entries[owner]
	if entry == nil {
		b.evictLocked()
		entry = &ProvimuxSessionBookEntry{Scope: key.Scope, Provider: key.Provider, Session: key.Session, ModelKey: key.ModelKey, Key: key.Key, RouteModel: key.RouteModel}
		b.entries[owner] = entry
	}
	entry.LastTouched = now
	entry.TTL = ttl
	entry.PruneAt = now.Add(ttl)
	if b.nextPrune.IsZero() || entry.PruneAt.Before(b.nextPrune) {
		b.nextPrune = entry.PruneAt
	}
	entry.addScope(scope)
	if key.Parent != "" {
		entry.Parent = key.Parent
	}
	if key.Socket {
		entry.Socket = true
	}
	if key.RouteModel != "" {
		entry.RouteModel = key.RouteModel
	}
	if !holds {
		return
	}
	switch {
	case entry.Current == "" || binding.Returned != entry.lifeReturned:
		// New, or the rule returned the conversation since (design section 15): a new stretch from its first route.
		entry.Current, entry.Since, entry.Previous, entry.PreviousAt = res.AuthID, now, "", time.Time{}
		b.newLifeLocked(entry, binding)
	case entry.Current != res.AuthID:
		entry.Previous, entry.PreviousAt = entry.Current, now
		entry.Current, entry.Since = res.AuthID, now
		b.newLifeLocked(entry, binding)
	case entry.Life == 0 || entry.lifeCache.Value() != binding.Cache || entry.lifeBorn != binding.Born:
		// The key was bound again after its previous life ended on the same account.
		entry.Since, entry.Previous, entry.PreviousAt = now, "", time.Time{}
		b.newLifeLocked(entry, binding)
	}
	entry.LastSuccess = now
}

// newLifeLocked gives entry a new life number, for binding's cache and the rule's returns under its key so far.
func (b *ProvimuxSessionBook) newLifeLocked(entry *ProvimuxSessionBookEntry, binding provimuxSeamBinding) {
	b.lives++
	entry.Life = b.lives
	entry.lifeCache = weak.Make(binding.Cache)
	entry.lifeReturned = binding.Returned
	entry.lifeBorn = binding.Born
}

// pruneLocked drops the entries whose binding expired: once their time is past (their last answer plus the cache's
// TTL) and upstream's cache holds no binding for them. An entry whose binding upstream still holds (others refresh
// it) gets another TTL. It runs only when the earliest such time is past, so it costs nothing in between.
func (b *ProvimuxSessionBook) pruneLocked(affinity *SessionAffinitySelector, now time.Time) {
	if b.nextPrune.IsZero() || now.Before(b.nextPrune) {
		return
	}
	next := time.Time{}
	for owner, entry := range b.entries {
		if now.Before(entry.PruneAt) {
			if next.IsZero() || entry.PruneAt.Before(next) {
				next = entry.PruneAt
			}
			continue
		}
		if binding, ok := provimuxSeamLookup(affinity, entry.Key); ok && binding.Session == entry.Session {
			entry.PruneAt = now.Add(entry.TTL)
			if next.IsZero() || entry.PruneAt.Before(next) {
				next = entry.PruneAt
			}
			continue
		}
		delete(b.entries, owner)
	}
	b.nextPrune = next
}

// evictLocked drops the least recently answered entry when the book is full.
func (b *ProvimuxSessionBook) evictLocked() {
	if len(b.entries) < provimuxSessionBookLimit {
		return
	}
	var oldestOwner provimuxConversation
	var oldest time.Time
	found := false
	for owner, entry := range b.entries {
		if !found || entry.LastTouched.Before(oldest) {
			oldestOwner, oldest, found = owner, entry.LastTouched, true
		}
	}
	delete(b.entries, oldestOwner)
}
