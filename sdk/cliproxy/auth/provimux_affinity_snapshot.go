package auth

// Provimux layer: session affinity's session cache, copied out of memory and put back after a
// restart.
//
// Nothing here runs on a request. Capture copies the SessionCache groups of a
// SessionAffinitySelector under the cache's read lock, in the cache's own eviction order, and
// returns them; the caller encrypts and writes them after the lock is released. Restore puts them
// back into a selector that has served nothing yet, in the same order, with the same keys and
// selection sequence, each with what was left of its own lifetime. After that the bindings live in
// memory by upstream's rules alone.
//
// Only the session cache is kept. The LCP matcher (conversations matched by their prefix) is not:
// a conversation the matcher was holding is bound again after a restart, as a new one would be.
//
// An entry names its account by a token the caller derives from the account's stable vendor
// identity (never a file name); restore puts it back only on the account that has that token now.
//
// Whether two builds mean the same thing by an entry is not assumed: every snapshot carries a pin,
// sample requests with what the writing build's selector made of them (the keys, the binding, the
// eviction order, the lifetime left after a refresh, an expiry, an eviction). The reading build
// runs the same samples through its own selector. Where a sample of one kind of conversation
// differs (a "claude:" or "msg:" key, say), the entries holding a key of that kind are left out;
// where a sample of the rules every entry follows differs (order, lifetimes, expiry, eviction, the
// model key, what an entry holds), the snapshot is ignored.

import (
	"fmt"
	"sort"
	"time"
)

// ProvimuxAffinityFormat is the version of the snapshot's contents. 3: an entry also holds the
// binding's caller scope (apart from its keys), aliases and cross-account mark (upstream's binding
// since 8.1.9 and 8.1.10; the scope is part of upstream's key since 8.1.10).
const ProvimuxAffinityFormat = 3

// ProvimuxAffinityState is what one snapshot holds. Times are Unix nanoseconds.
type ProvimuxAffinityState struct {
	Format    int                       `json:"format"`
	Pin       ProvimuxAffinityPin       `json:"pin"`
	WrittenAt int64                     `json:"written_at"`
	TTL       int64                     `json:"ttl"`
	Sessions  []ProvimuxAffinitySession `json:"sessions,omitempty"`
}

// ProvimuxAffinitySession is one SessionCache group, as upstream holds it. Sessions are listed in
// the cache's eviction order (oldest first).
type ProvimuxAffinitySession struct {
	Account string `json:"account"`
	// Scope is the caller scope (a client key's) upstream made the binding under, taken out of the
	// keys: Keys hold upstream's keys without it, and restore puts it back. In memory it is the scope
	// itself; the caller writes a token of it to disk instead and maps the token back before a
	// restore, so the file never holds a caller-scope hash.
	Scope     string   `json:"scope,omitempty"`
	Keys      []string `json:"keys"`
	ExpiresAt int64    `json:"expires_at"`
	SessionID string   `json:"session_id,omitempty"`
	Provider  string   `json:"provider,omitempty"`
	Sequence  uint64   `json:"sequence,omitempty"`
	// The rest of upstream's binding, as it holds it (the maps keyed by upstream's keys without the
	// scope).
	AliasSessionIDs      []string          `json:"alias_session_ids,omitempty"`
	AffinityOnlyAliases  []string          `json:"affinity_only_aliases,omitempty"`
	AliasKeySessionIDs   map[string]string `json:"alias_key_session_ids,omitempty"`
	PrimaryKeySessionIDs map[string]string `json:"primary_key_session_ids,omitempty"`
	CrossAccount         bool              `json:"cross_account,omitempty"`
}

// ProvimuxAffinityRestored counts what a restore put back and what it left out.
type ProvimuxAffinityRestored struct {
	Sessions        int `json:"sessions"`
	Expired         int `json:"expired"`
	UnknownAccounts int `json:"unknown_accounts"`
	// UnknownScopes: entries of client keys not configured now (set by the caller, which maps the
	// scopes back).
	UnknownScopes int `json:"unknown_scopes"`
	// OtherBuild: entries of a kind of conversation this build names or keeps differently.
	OtherBuild int `json:"other_build"`
	// OtherBuildKinds are those kinds (the prefix of the conversation's identity, e.g. "msg").
	OtherBuildKinds []string `json:"other_build_kinds,omitempty"`
}

func provimuxAffinitySelector(selector Selector) (*SessionAffinitySelector, error) {
	affinity, ok := selector.(*SessionAffinitySelector)
	if !ok || affinity == nil || affinity.cache == nil {
		return nil, fmt.Errorf("session affinity is not in use")
	}
	return affinity, nil
}

// ProvimuxAffinityCapture copies the selector's session cache. account maps an auth ID and the
// entry's last use to the account's token; an entry it refuses (no stable identity, or an
// identity that changed after that use) is left out. The cache's read lock is held only while
// copying.
func ProvimuxAffinityCapture(selector Selector, account func(authID string, lastUse time.Time) (string, bool), now time.Time) (*ProvimuxAffinityState, error) {
	affinity, errSelector := provimuxAffinitySelector(selector)
	if errSelector != nil {
		return nil, errSelector
	}
	pin, errPin := ProvimuxAffinityCurrentPin()
	if errPin != nil {
		return nil, errPin
	}
	cache := affinity.cache
	cache.mu.RLock()
	ttl := cache.ttl
	groups := make([]sessionEntry, 0, len(cache.groups))
	if cache.evictionOrder != nil {
		for element := cache.evictionOrder.Front(); element != nil; element = element.Next() {
			primaryKey, _ := element.Value.(string)
			if group, ok := cache.groups[primaryKey]; ok {
				group.aliases = append([]string(nil), group.aliases...)
				groups = append(groups, group)
			}
		}
	}
	cache.mu.RUnlock()

	state := &ProvimuxAffinityState{Format: ProvimuxAffinityFormat, Pin: pin, WrittenAt: now.UnixNano(), TTL: int64(ttl)}
	for _, group := range groups {
		if !now.Before(group.expiresAt) || len(group.aliases) == 0 {
			continue
		}
		token, known := account(group.authID, group.expiresAt.Add(-ttl))
		if !known {
			continue
		}
		binding := group.binding
		scope, keys, aliasKeys, primaryKeys, whole := provimuxAffinityUnscope(group.aliases, binding)
		if !whole {
			continue // keys and binding disagree on the caller scope: nothing certain to put back
		}
		var affinityOnly []string
		for alias := range binding.affinityOnlyAliases {
			affinityOnly = append(affinityOnly, alias)
		}
		sort.Strings(affinityOnly)
		state.Sessions = append(state.Sessions, ProvimuxAffinitySession{
			Account: token, Scope: scope, Keys: keys, ExpiresAt: group.expiresAt.UnixNano(),
			SessionID: binding.sessionID, Provider: binding.provider, Sequence: binding.sequence,
			AliasSessionIDs:     append([]string(nil), binding.aliasSessionIDs...),
			AffinityOnlyAliases: affinityOnly, AliasKeySessionIDs: aliasKeys,
			PrimaryKeySessionIDs: primaryKeys, CrossAccount: group.crossAccount,
		})
	}
	return state, nil
}

// ProvimuxAffinityRestore puts a snapshot's bindings into a selector that has served nothing yet.
// accounts maps a token to the auth ID that has it now. An entry lives until the earlier of its
// own expiry and its last use plus the TTL configured now; a snapshot written in the future, older
// than the TTL, of another format, or whose pin this build does not reproduce restores nothing.
func ProvimuxAffinityRestore(selector Selector, state *ProvimuxAffinityState, accounts map[string]string, now time.Time) (ProvimuxAffinityRestored, error) {
	var out ProvimuxAffinityRestored
	affinity, errSelector := provimuxAffinitySelector(selector)
	if errSelector != nil {
		return out, errSelector
	}
	if state == nil {
		return out, nil
	}
	if state.Format != ProvimuxAffinityFormat {
		return out, fmt.Errorf("snapshot of another format (%d)", state.Format)
	}
	differs, errPin := ProvimuxAffinityCheckPin(state.Pin)
	if errPin != nil {
		return out, errPin
	}
	for kind := range differs {
		out.OtherBuildKinds = append(out.OtherBuildKinds, kind)
	}
	sort.Strings(out.OtherBuildKinds)
	cache := affinity.cache
	ttl := cache.ttl
	written := time.Unix(0, state.WrittenAt)
	if written.After(now) {
		return out, fmt.Errorf("snapshot written in the future (%s)", written.UTC().Format(time.RFC3339))
	}
	if now.Sub(written) >= ttl {
		return out, fmt.Errorf("snapshot older than session-affinity-ttl")
	}
	oldTTL := time.Duration(state.TTL)
	if oldTTL <= 0 {
		return out, fmt.Errorf("snapshot without a ttl")
	}

	cache.mu.Lock()
	defer cache.mu.Unlock()
	cache.ensureInitializedLocked()
	for _, session := range state.Sessions {
		if provimuxAffinityAnyKind(session.Keys, differs) {
			out.OtherBuild++
			continue
		}
		authID, known := accounts[session.Account]
		if !known {
			out.UnknownAccounts++
			continue
		}
		expires := provimuxAffinityExpiry(time.Unix(0, session.ExpiresAt), oldTTL, ttl, written)
		if !expires.After(now) || len(session.Keys) == 0 {
			out.Expired++
			continue
		}
		binding := sessionBinding{sessionID: session.SessionID, provider: session.Provider, sequence: session.Sequence,
			callerScope: session.Scope, aliasSessionIDs: append([]string(nil), session.AliasSessionIDs...),
			aliasKeySessionIDs:   provimuxAffinityRescopeMap(session.Scope, session.AliasKeySessionIDs),
			primaryKeySessionIDs: provimuxAffinityRescopeMap(session.Scope, session.PrimaryKeySessionIDs)}
		if len(binding.aliasSessionIDs) == 0 {
			binding.aliasSessionIDs = nil
		}
		if len(session.AffinityOnlyAliases) > 0 {
			binding.affinityOnlyAliases = make(map[string]struct{}, len(session.AffinityOnlyAliases))
			for _, alias := range session.AffinityOnlyAliases {
				binding.affinityOnlyAliases[alias] = struct{}{}
			}
		}
		if binding.sequence > cache.bindingSequence {
			cache.bindingSequence = binding.sequence
		}
		// In the snapshot's order, which is the old cache's eviction order: the new cache's
		// eviction order is the same.
		keys := make([]string, 0, len(session.Keys))
		for _, key := range session.Keys {
			keys = append(keys, provimuxAffinityScoped(session.Scope, key))
		}
		cache.replaceAliasGroupsLocked(authID, expires, keys, binding, session.CrossAccount)
		out.Sessions++
	}
	return out, nil
}

// ProvimuxAccountIdentity returns the identity of the account behind an auth as its vendor names it, or false when
// the gateway does not hold one (its bindings are then neither written nor restored). It is the account marker's
// rule (provimux_account_marker.go, answered-by.md 2.2): exactly the credentials whose marker begins with "a." have
// one. Those whose marker begins with "s." (a Kimi login, an AI Studio connection, a credential a plugin made or
// held only in memory, a Claude login without an organisation id or with an account id the gateway made up, a
// Codex login without a user, a login missing the fields its vendor's rule reads) have none: their identity would
// be the login file itself, which another account's login can take.
func ProvimuxAccountIdentity(auth *Auth) (string, bool) {
	basis, identity := provimuxAccountIdentity(auth)
	if basis != provimuxBasisAccount || len(identity) == 0 {
		return "", false
	}
	return string(identity), true
}
