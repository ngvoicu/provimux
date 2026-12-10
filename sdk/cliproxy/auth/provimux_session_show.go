package auth

// This file calls the seam and exported names only.

import (
	"crypto/sha256"
	"encoding/base32"
	"encoding/binary"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/thinking"
)

// provimuxResolved is a conversation as a client key names it: whether the key was seen using it, the book's entry,
// and upstream's binding now.
type provimuxResolved struct {
	affinity   *SessionAffinitySelector
	mode       string
	seen       bool
	entry      ProvimuxSessionBookEntry
	bound      bool
	binding    provimuxSeamBinding
	auth       *Auth
	clientType string
}

// resolve finds the conversation named by headers and body for the routed name, among those scope was seen using.
// The book's entries are found by the conversation's parts, never by upstream's joined string; the binding found is
// shown only while it belongs to that conversation (upstream's binding was last chosen for that session).
func (b *ProvimuxSessionBook) resolve(scope string, headers http.Header, body []byte, routed string) provimuxResolved {
	var r provimuxResolved
	m := b.Manager()
	r.affinity, r.mode = provimuxSeamAffinity(m)
	if r.mode != provimuxAffinityOn {
		return r
	}
	session, clientType := provimuxSeamNamedSession(headers, body)
	modelKey := provimuxSeamModelKey(routed)
	scope = strings.TrimSpace(scope)
	if session == "" || modelKey == "" || scope == "" {
		return r
	}
	r.clientType = clientType
	var candidates []ProvimuxSessionBookEntry
	b.mu.Lock()
	b.pruneLocked(r.affinity, provimuxSessionRouteNow())
	for owner, entry := range b.entries {
		if owner.Session == session && owner.ModelKey == modelKey && entry.hasScope(scope) {
			copied := *entry
			copied.Scopes = nil
			candidates = append(candidates, copied)
		}
	}
	b.mu.Unlock()
	if len(candidates) == 0 {
		return r
	}
	r.seen = true
	sort.Slice(candidates, func(i, j int) bool {
		if !candidates[i].LastTouched.Equal(candidates[j].LastTouched) {
			return candidates[i].LastTouched.After(candidates[j].LastTouched)
		}
		return candidates[i].Provider < candidates[j].Provider
	})
	r.entry = candidates[0]
	for _, candidate := range candidates {
		binding, ok := provimuxSeamLookup(r.affinity, candidate.Key)
		if !ok || binding.Session != candidate.Session {
			continue
		}
		auth, okAuth := m.GetByID(binding.AuthID)
		if !okAuth || auth == nil {
			// An account no longer registered: upstream drops such a binding itself at the next request.
			continue
		}
		r.entry, r.bound, r.binding, r.auth = candidate, true, binding, auth
		break
	}
	return r
}

// lifeToken is the token for expect: it names one life of one conversation's binding (design section 4.5), and
// nothing else: not the account, not upstream's sequence.
func (b *ProvimuxSessionBook) lifeToken(owner provimuxConversation, life uint64) string {
	h := sha256.New()
	h.Write(b.salt[:])
	var number [8]byte
	binary.BigEndian.PutUint64(number[:], life)
	h.Write(number[:])
	for _, part := range []string{owner.Provider, owner.Session, owner.ModelKey} {
		binary.BigEndian.PutUint64(number[:], uint64(len(part)))
		h.Write(number[:])
		h.Write([]byte(part))
	}
	return "b." + strings.ToLower(base32.StdEncoding.WithPadding(base32.NoPadding).EncodeToString(h.Sum(nil)))[:16]
}

// heldLife is the life the book holds for the binding found, or 0 where the book does not hold it (no answer seen on
// it yet).
func heldLife(entry ProvimuxSessionBookEntry, binding provimuxSeamBinding) uint64 {
	if entry.Life == 0 || entry.Current != binding.AuthID || entry.lifeCache.Value() != binding.Cache || entry.lifeBorn != binding.Born {
		return 0
	}
	return entry.Life
}

// ProvimuxSessionModelName is the name as the answers give it: the name, without a thinking suffix.
func ProvimuxSessionModelName(model string) string {
	model = strings.TrimSpace(model)
	if parsed := thinking.ParseSuffix(model); strings.TrimSpace(parsed.ModelName) != "" {
		return strings.TrimSpace(parsed.ModelName)
	}
	return model
}

func provimuxTime(t time.Time) string {
	return t.UTC().Format(time.RFC3339)
}

func provimuxTimePtr(t time.Time) *string {
	if t.IsZero() {
		return nil
	}
	s := provimuxTime(t)
	return &s
}

// provimuxRoutedName is routed_model: the routed name when the request path routes the asked name to another, else
// nil.
func provimuxRoutedName(asked, routed string) *string {
	asked, routed = ProvimuxSessionModelName(asked), ProvimuxSessionModelName(routed)
	if routed == "" || routed == asked {
		return nil
	}
	return &routed
}

// Show answers POST /v1/provimux/session-route for a name the request path routes as it is.
func (b *ProvimuxSessionBook) Show(scope string, headers http.Header, body []byte, model string) ProvimuxSessionRoute {
	return b.ShowRouted(scope, headers, body, model, model)
}

// ShowRouted answers POST /v1/provimux/session-route for a client key's caller scope: asked is the name the client
// sent, routed the name the request path routes it to (auto resolved). It changes nothing: no binding is made, moved
// or refreshed. Every call answers from the state at that moment.
func (b *ProvimuxSessionBook) ShowRouted(scope string, headers http.Header, body []byte, asked, routed string) ProvimuxSessionRoute {
	r := b.resolve(scope, headers, body, routed)
	return b.show(r, asked, routed, provimuxSessionRouteNow())
}

func (b *ProvimuxSessionBook) show(r provimuxResolved, asked, routed string, now time.Time) ProvimuxSessionRoute {
	out := ProvimuxSessionRoute{
		ObservedAt:   provimuxTime(now),
		Affinity:     r.mode,
		Conversation: "not-seen",
		Model:        ProvimuxSessionModelName(asked),
		RoutedModel:  provimuxRoutedName(asked, routed),
		First:        []ProvimuxRoute{},
		Rule:         provimuxSessionRuleOf(b.Manager()),
	}
	if r.mode != provimuxAffinityOn {
		out.Conversation = "not-bound"
		return out
	}
	if !r.seen {
		return out
	}
	out.Subagent = r.entry.Parent != ""
	out.WebsocketMayHold = r.entry.Socket || r.clientType == "codex"
	if !r.bound {
		out.Conversation = "not-bound"
		return out
	}
	m := b.Manager()
	name := ProvimuxSessionModelName(r.entry.RouteModel)
	out.Conversation = "bound"
	if life := heldLife(r.entry, r.binding); life != 0 {
		token := b.lifeToken(r.entry.owner(), life)
		out.Binding = &token
	}

	route := provimuxRouteOf(r.auth, name)
	bound := &ProvimuxSessionBound{Route: route, Origin: "not-known"}
	if r.entry.Current == r.binding.AuthID && !r.entry.Since.IsZero() {
		bound.Since = provimuxTimePtr(r.entry.Since)
		bound.Origin = "first"
		if r.entry.Previous != "" {
			bound.Origin = "fallback"
			bound.FellBackAt = provimuxTimePtr(r.entry.PreviousAt)
			previous, _ := m.GetByID(r.entry.Previous)
			fellBackFrom := provimuxRouteOf(previous, name)
			bound.FellBackFrom = &fellBackFrom
		}
	}
	out.Bound = bound

	_, available := provimuxSeamRoutes(m, r.entry.Provider, r.entry.RouteModel, now)
	out.First = provimuxRoutesOf(provimuxSeamHighest(available), name)
	if !route.Unlisted {
		position := b.position(r, name, now)
		out.Position = &position
	}
	return out
}

// position judges the binding against the accounts the list shows for its name now (session-route.md 6.1): whether
// one of a higher priority than the bound one serves it, whether such a one is free, and, when none is, when the first
// recorded cooldown among them ends. Facts about the name, never per account.
func (b *ProvimuxSessionBook) position(r provimuxResolved, name string, now time.Time) ProvimuxSessionPosition {
	m := b.Manager()
	serving, available := provimuxSeamRoutes(m, r.entry.Provider, r.entry.RouteModel, now)
	boundPriority := r.auth.Priority()
	var position ProvimuxSessionPosition
	for _, auth := range serving {
		if auth.Priority() > boundPriority && provimuxListed(auth, name) {
			position.BelowFirst = true
		}
	}
	for _, auth := range available {
		if auth.Priority() > boundPriority && provimuxListed(auth, name) {
			position.HigherPriorityFree = true
		}
	}
	if !position.HigherPriorityFree {
		var earliest time.Time
		for _, auth := range serving {
			if auth.Priority() <= boundPriority || !provimuxListed(auth, name) {
				continue
			}
			view, ok := m.ProvimuxRouteCooldowns(auth, []string{r.entry.RouteModel}, now)[r.entry.RouteModel]
			if !ok || !view.RetryAt.After(now) {
				continue
			}
			if earliest.IsZero() || view.RetryAt.Before(earliest) {
				earliest = view.RetryAt
			}
		}
		position.HigherPriorityFreeAt = provimuxTimePtr(earliest)
	}
	return position
}
