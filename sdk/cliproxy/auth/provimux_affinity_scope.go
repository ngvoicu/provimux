package auth

import (
	"strings"
	"time"

	cliproxysession "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
)

// provimuxAffinityScopeSeparator is what upstream puts between a caller scope and the rest of a key
// (sessionAffinityCacheKey).
const provimuxAffinityScopeSeparator = "\x00"

// provimuxAffinityScoped is upstream's key for an unscoped key under scope.
func provimuxAffinityScoped(scope, key string) string {
	if scope == "" {
		return key
	}
	return scope + provimuxAffinityScopeSeparator + key
}

// provimuxAffinityUnscope takes the caller scope out of a group's keys and its binding's maps. whole
// is false when a key's scope is not the binding's.
func provimuxAffinityUnscope(keys []string, binding sessionBinding) (scope string, unscoped []string, aliasKeys, primaryKeys map[string]string, whole bool) {
	scope = binding.callerScope
	strip := func(key string) (string, bool) {
		head, rest, scoped := strings.Cut(key, provimuxAffinityScopeSeparator)
		if !scoped {
			return key, scope == ""
		}
		return rest, head == scope && scope != ""
	}
	for _, key := range keys {
		rest, ok := strip(key)
		if !ok {
			return "", nil, nil, nil, false
		}
		unscoped = append(unscoped, rest)
	}
	for _, pair := range []struct {
		in  map[string]string
		out *map[string]string
	}{{binding.aliasKeySessionIDs, &aliasKeys}, {binding.primaryKeySessionIDs, &primaryKeys}} {
		if len(pair.in) == 0 {
			continue
		}
		*pair.out = make(map[string]string, len(pair.in))
		for key, sessionID := range pair.in {
			rest, ok := strip(key)
			if !ok {
				return "", nil, nil, nil, false
			}
			(*pair.out)[rest] = sessionID
		}
	}
	return scope, unscoped, aliasKeys, primaryKeys, true
}

// provimuxAffinityRescopeMap puts scope back into the keys of a binding's map.
func provimuxAffinityRescopeMap(scope string, in map[string]string) map[string]string {
	if len(in) == 0 {
		return nil
	}
	out := make(map[string]string, len(in))
	for key, sessionID := range in {
		out[provimuxAffinityScoped(scope, key)] = sessionID
	}
	return out
}

// ProvimuxLookupAffinityInScope is upstream's LookupAffinity for a binding made under a caller scope (a client key's):
// since 8.1.10 upstream keys every binding by the request's caller scope, and LookupAffinity reads only the bindings
// made without one. The same candidates, providers and answers ("bound", "unbound", "ambiguous", "unsupported");
// only the session cache, not the prefix matcher. It reads; it refreshes and changes nothing.
func (s *SessionAffinitySelector) ProvimuxLookupAffinityInScope(provider, model, sessionID, callerScope string) (string, string) {
	if s == nil || s.cache == nil {
		return "", "unsupported"
	}
	provider, model, sessionID = strings.TrimSpace(provider), strings.TrimSpace(model), strings.TrimSpace(sessionID)
	if provider == "" || model == "" || sessionID == "" {
		return "", "unbound"
	}
	modelKey := canonicalModelKey(model)
	if modelKey == "" {
		modelKey = model
	}
	providers := []string{provider}
	if provider != "mixed" {
		providers = append(providers, "mixed")
	}
	found := map[string]struct{}{}
	for _, candProvider := range providers {
		for _, cand := range sessionAffinityCandidateIDs(sessionID) {
			key := sessionAffinityCacheKey(candProvider, cliproxysession.BoundSessionIdentity(cand), modelKey, strings.TrimSpace(callerScope))
			if authID, ok := s.cache.Get(key); ok && authID != "" {
				found[authID] = struct{}{}
			}
		}
	}
	switch len(found) {
	case 0:
		return "", "unbound"
	case 1:
		for authID := range found {
			return authID, "bound"
		}
	}
	return "", "ambiguous"
}

// provimuxAffinityExpiry is the earlier of an entry's own expiry and its last use plus the TTL
// configured now, and never later than the snapshot's time plus that TTL.
func provimuxAffinityExpiry(expires time.Time, oldTTL, ttl time.Duration, written time.Time) time.Time {
	if lastUse := expires.Add(-oldTTL); lastUse.Add(ttl).Before(expires) {
		expires = lastUse.Add(ttl)
	}
	if latest := written.Add(ttl); expires.After(latest) {
		expires = latest
	}
	return expires
}
