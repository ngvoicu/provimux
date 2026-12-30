package auth

// This file calls the seam and exported names only.

import (
	"net/http"
)

// Release answers POST /v1/provimux/session-route/release for a name the request path routes as it is.
func (b *ProvimuxSessionBook) Release(scope string, headers http.Header, body []byte, model, expect string) (ProvimuxSessionRelease, *ProvimuxSessionRoute) {
	return b.ReleaseRouted(scope, headers, body, model, model, expect)
}

// ReleaseRouted answers POST /v1/provimux/session-route/release for a client key's caller scope. Without expect it
// removes whatever is bound for the conversation. With expect (any non-empty string: the handler refuses an empty
// one), it removes the binding only while the life the token names lasts (design section 4.5): the life is checked
// and the binding removed under the book's lock, in that order, so no answer can start a new life between them;
// otherwise nothing is removed and conflict is the state now (409). A binding that is gone answers released: false.
// It removes the binding and every alias of it from upstream's cache, and nothing else.
func (b *ProvimuxSessionBook) ReleaseRouted(scope string, headers http.Header, body []byte, asked, routed, expect string) (ProvimuxSessionRelease, *ProvimuxSessionRoute) {
	r := b.resolve(scope, headers, body, routed)
	now := provimuxSessionRouteNow()
	out := ProvimuxSessionRelease{ObservedAt: provimuxTime(now), Affinity: r.mode, Conversation: "not-bound",
		Model: ProvimuxSessionModelName(asked), RoutedModel: provimuxRoutedName(asked, routed), Next: []ProvimuxRoute{}}
	if r.mode != provimuxAffinityOn {
		return out, nil
	}
	if !r.seen {
		out.Conversation = "not-seen"
		return out, nil
	}
	out.WebsocketMayHold = r.entry.Socket || r.clientType == "codex"
	if !r.bound {
		return out, nil
	}
	if hook := provimuxSeamBeforeRemove; hook != nil {
		hook()
	}
	owner := r.entry.owner()
	var removedAuth string
	conflict := false
	b.mu.Lock()
	entry := b.entries[owner]
	if expect != "" {
		if entry == nil || entry.Life == 0 || b.lifeToken(owner, entry.Life) != expect {
			conflict = true
		}
	}
	if !conflict && entry != nil {
		held, heldCache, heldBorn := entry.Current, entry.lifeCache.Value(), entry.lifeBorn
		still := func(binding provimuxSeamBinding) bool {
			if binding.Session != owner.Session {
				return false
			}
			if expect != "" && (binding.AuthID != held || binding.Cache != heldCache || binding.Born != heldBorn) {
				return false
			}
			removedAuth = binding.AuthID
			return true
		}
		if provimuxSeamRelease(r.affinity, entry.Key, still) {
			entry.clearBinding()
		} else if expect != "" {
			if _, present := provimuxSeamLookup(r.affinity, entry.Key); present {
				conflict = true // bound now, but not in the life the token names
			}
		}
	}
	b.mu.Unlock()
	if conflict {
		state := b.show(b.resolve(scope, headers, body, routed), asked, routed, provimuxSessionRouteNow())
		return ProvimuxSessionRelease{}, &state
	}
	if removedAuth == "" {
		return out, nil
	}
	b.releasedByClient.Add(1)
	m := b.Manager()
	name := ProvimuxSessionModelName(r.entry.RouteModel)
	was := ProvimuxRoute{Unlisted: true}
	if auth, ok := m.GetByID(removedAuth); ok {
		was = provimuxRouteOf(auth, name)
	}
	_, available := provimuxSeamRoutes(m, r.entry.Provider, r.entry.RouteModel, now)
	out.Released = true
	out.Was = &was
	out.Next = provimuxRoutesOf(provimuxSeamHighest(available), name)
	return out, nil
}
