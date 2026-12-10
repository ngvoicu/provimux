package auth

import (
	"encoding/json"
	"sort"
	"strings"
	"sync/atomic"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

// Provimux: session-route (.github/provimux/design/session-route.md 3 and 4). The book is a note about upstream's
// session bindings, never their source: every reader asks upstream's cache first (through the seam). A client key sees
// and releases only a conversation the book has seen that key use since the gateway started. Releasing removes the
// binding from upstream's cache and nothing else: nothing is sent, no account's
// state changes. The automatic return (the rule, design section 15) is provimux_session_return.go's: the book only
// reads its state for the show, and takes a return by the rule as the end of a binding's life. This file calls the
// seam and exported names only.

// provimuxSessionBookLimit is the number of conversations the book keeps; the least recently answered go first.
const provimuxSessionBookLimit = 4096

// provimuxSessionScopeLimit is the number of client keys (caller scopes) kept per conversation.
const provimuxSessionScopeLimit = 4

// provimuxSessionRouteClock is the clock of session-route: the book's times, the show's "now" and the availability it
// judges. Tests set it (SetProvimuxSessionRouteClockForTest); nothing here sleeps or waits for it.
var provimuxSessionRouteClock atomic.Pointer[func() time.Time]

// provimuxSessionRouteNow is the one clock of session-route.
func provimuxSessionRouteNow() time.Time {
	if clock := provimuxSessionRouteClock.Load(); clock != nil {
		return (*clock)()
	}
	return time.Now()
}

// SetProvimuxSessionRouteClockForTest replaces session-route's clock and returns the function that puts the previous
// one back. For tests only.
func SetProvimuxSessionRouteClockForTest(clock func() time.Time) (restore func()) {
	previous := provimuxSessionRouteClock.Load()
	if clock == nil {
		provimuxSessionRouteClock.Store(nil)
	} else {
		provimuxSessionRouteClock.Store(&clock)
	}
	return func() { provimuxSessionRouteClock.Store(previous) }
}

// ProvimuxRoute is one account that serves a name, exactly as a row of GET /v1/models?include=entries gives it without
// contract 2's statements of it (answered, expected, adds); or, for an account that list does not show now (disabled, or no longer serving the name), only {"listed": false}.
type ProvimuxRoute struct {
	Provider string `json:"provider"`
	Kind     string `json:"kind"`
	Priority int    `json:"priority"`
	Host     string `json:"host,omitempty"`
	Account  string `json:"account,omitempty"`
	// Unlisted: the list does not show this account now; nothing else of it is given.
	Unlisted bool `json:"-"`
}

// MarshalJSON writes a listed route as the list's row and an unlisted one as {"listed":false}.
func (r ProvimuxRoute) MarshalJSON() ([]byte, error) {
	if r.Unlisted {
		return []byte(`{"listed":false}`), nil
	}
	type row ProvimuxRoute
	return json.Marshal(row(r))
}

// UnmarshalJSON reads either form.
func (r *ProvimuxRoute) UnmarshalJSON(data []byte) error {
	var probe struct {
		Listed *bool `json:"listed"`
	}
	if err := json.Unmarshal(data, &probe); err != nil {
		return err
	}
	if probe.Listed != nil && !*probe.Listed {
		*r = ProvimuxRoute{Unlisted: true}
		return nil
	}
	type row ProvimuxRoute
	var value row
	if err := json.Unmarshal(data, &value); err != nil {
		return err
	}
	*r = ProvimuxRoute(value)
	return nil
}

// provimuxListed reports whether GET /v1/models?include=entries shows auth for the model named model now: the list
// gives every enabled credential under each model ID the registry holds for it.
func provimuxListed(auth *Auth, model string) bool {
	if auth == nil || auth.Disabled {
		return false
	}
	model = strings.TrimSpace(model)
	for _, info := range registry.GetGlobalRegistry().GetModelsForClient(auth.ID) {
		if info != nil && info.ID == model {
			return true
		}
	}
	return false
}

// provimuxRouteOf is auth's row for model: the fields of include=entries's row but answered, expected and adds, and
// nothing else, or {"listed":false}.
func provimuxRouteOf(auth *Auth, model string) ProvimuxRoute {
	if !provimuxListed(auth, model) {
		return ProvimuxRoute{Unlisted: true}
	}
	return ProvimuxRoute{Provider: auth.Provider, Kind: auth.AuthKind(), Priority: auth.Priority(), Host: auth.BaseURLHost(), Account: auth.ProvimuxAccountMarker()}
}

// provimuxRoutesOf are the listed rows of auths for model, in the order of include=entries: highest priority first.
func provimuxRoutesOf(auths []*Auth, model string) []ProvimuxRoute {
	out := make([]ProvimuxRoute, 0, len(auths))
	for _, auth := range auths {
		if route := provimuxRouteOf(auth, model); !route.Unlisted {
			out = append(out, route)
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].Priority != out[j].Priority {
			return out[i].Priority > out[j].Priority
		}
		if out[i].Provider != out[j].Provider {
			return out[i].Provider < out[j].Provider
		}
		if out[i].Kind != out[j].Kind {
			return out[i].Kind < out[j].Kind
		}
		return out[i].Account < out[j].Account
	})
	return out
}

// ProvimuxSessionBound is SessionRoute.bound.
type ProvimuxSessionBound struct {
	Route        ProvimuxRoute  `json:"route"`
	Since        *string        `json:"since"`
	Origin       string         `json:"origin"`
	FellBackFrom *ProvimuxRoute `json:"fell_back_from"`
	FellBackAt   *string        `json:"fell_back_at"`
}

// ProvimuxSessionPosition is SessionRoute.position. HigherPriorityFreeAt: when a higher-priority
// route is expected free, one time for the name, never per account.
type ProvimuxSessionPosition struct {
	BelowFirst           bool    `json:"below_first"`
	HigherPriorityFree   bool    `json:"higher_priority_free"`
	HigherPriorityFreeAt *string `json:"higher_priority_free_at"`
}

// ProvimuxSessionRule is SessionRoute.rule (design section 15): whether the rule runs, and the operator's time (null
// when not set).
type ProvimuxSessionRule struct {
	InEffect   bool     `json:"in_effect"`
	ColdAfterS *float64 `json:"cold_after_s"`
}

// ProvimuxSessionRoute is the answer of POST /v1/provimux/session-route (SessionRoute in session-route/openapi.yaml).
type ProvimuxSessionRoute struct {
	ObservedAt       string                   `json:"observed_at"`
	Affinity         string                   `json:"affinity"`
	Conversation     string                   `json:"conversation"`
	Model            string                   `json:"model"`
	RoutedModel      *string                  `json:"routed_model"`
	Binding          *string                  `json:"binding"`
	Bound            *ProvimuxSessionBound    `json:"bound"`
	Position         *ProvimuxSessionPosition `json:"position"`
	First            []ProvimuxRoute          `json:"first"`
	Rule             ProvimuxSessionRule      `json:"rule"`
	WebsocketMayHold bool                     `json:"websocket_may_hold"`
	Subagent         bool                     `json:"subagent"`
}

// ProvimuxSessionRelease is the answer of POST /v1/provimux/session-route/release (Release in the contract).
type ProvimuxSessionRelease struct {
	ObservedAt       string          `json:"observed_at"`
	Affinity         string          `json:"affinity"`
	Released         bool            `json:"released"`
	Conversation     string          `json:"conversation"`
	Model            string          `json:"model"`
	RoutedModel      *string         `json:"routed_model"`
	Was              *ProvimuxRoute  `json:"was"`
	Next             []ProvimuxRoute `json:"next"`
	WebsocketMayHold bool            `json:"websocket_may_hold"`
}
