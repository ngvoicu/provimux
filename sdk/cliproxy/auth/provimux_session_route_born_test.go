package auth

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// Provimux: a binding's life ends wherever the binding ends (session-route.md 4.5, provimux_session_born.go). The
// management API's release by session and by credential (upstream's DELETE /v8/management/routing/session-affinity)
// removes a binding without the book seeing it; when the conversation is bound again to the same account, a token of
// the old binding must not release the new one.
func TestProvimuxSessionRouteManagementReleaseEndsTheLife(t *testing.T) {
	for _, mode := range []string{"session", "credential"} {
		t.Run(mode, func(t *testing.T) {
			f := newProvimuxSRFixture(t, "fill-first", false, nil)
			header := http.Header{"X-Session-Affinity": {"management-release"}}
			scope := provimuxSRScope("one")
			turn := func() {
				t.Helper()
				if err := f.turn(header, "", scope, nil); err != nil {
					t.Fatal(err)
				}
			}
			show := func() ProvimuxSessionRoute { return f.book.Show(scope, header, nil, provimuxSRModel) }
			turn()
			before := show()
			if before.Binding == nil {
				t.Fatal("no token for the first binding")
			}
			token := *before.Binding
			if mode == "session" {
				f.m.InvalidateSessionAffinity("affinity:management-release")
			} else {
				f.m.InvalidateAuthSessionAffinity(f.high)
			}
			if got := show(); got.Conversation != "not-bound" || got.Binding != nil {
				t.Fatalf("after the management release: %s, token %v", got.Conversation, got.Binding)
			}
			turn()
			after := show()
			if after.Binding == nil || *after.Binding == token {
				t.Fatalf("the binding made again on the same account kept the old token (%v)", after.Binding)
			}
			if released, conflict := f.book.Release(scope, header, nil, provimuxSRModel, token); released.Released || conflict == nil {
				t.Fatalf("the old token: released %v, conflict %v; want a conflict", released.Released, conflict != nil)
			}
			if released, conflict := f.book.Release(scope, header, nil, provimuxSRModel, *after.Binding); !released.Released || conflict != nil {
				t.Fatalf("the new token: released %v, conflict %v", released.Released, conflict != nil)
			}
		})
	}
}

// A failure the selector keeps the binding for leaves its life, and so its token, as they were: the book reads what
// the selector did instead of predicting it. Here session-affinity-rebind-on-models makes the model "never", while
// the global setting rebinds.
func TestProvimuxSessionRouteKeptBindingKeepsItsToken(t *testing.T) {
	for _, tc := range []struct {
		name   string
		models bool
		status int
	}{
		{"rebind-on-models never, a 429", true, http.StatusTooManyRequests},
		{"rebind-on-models never, a 500", true, http.StatusInternalServerError},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fail := make(chan struct{}, 1)
			call := func(_ context.Context, auth *Auth, _ cliproxyexecutor.Request) error {
				if strings.Contains(auth.ID, "low") {
					select {
					case <-fail:
						return &Error{HTTPStatus: tc.status, Message: "fault"}
					default:
					}
				}
				return nil
			}
			f := newProvimuxSRFixture(t, "round-robin", false, call)
			if tc.models {
				f.affinity.SetRebindOnModels([]string{provimuxSRModel})
			}
			scope := provimuxSRScope("sk-client-one")
			header := http.Header{"X-Session-Affinity": {"kept-0001"}}
			f.coolHigh(30 * time.Minute)
			if err := f.turn(header, "", scope, nil); err != nil {
				t.Fatal(err)
			}
			key := f.book.Entries()[0].Key
			before := f.book.Show(scope, header, nil, provimuxSRModel)
			if before.Binding == nil {
				t.Fatal("no token")
			}
			fail <- struct{}{}
			_ = f.turn(header, "", scope, nil)
			if id, ok := f.binding(key); !ok || id != f.low {
				t.Fatalf("premise: the selector keeps the binding on low (%q, %v)", id, ok)
			}
			after := f.book.Show(scope, header, nil, provimuxSRModel)
			if after.Conversation != "bound" || after.Binding == nil || *after.Binding != *before.Binding {
				t.Fatalf("after the kept failure: %s, token %v (before %s)", after.Conversation, after.Binding, *before.Binding)
			}
			if released, conflict := f.book.Release(scope, header, nil, provimuxSRModel, *before.Binding); !released.Released || conflict != nil {
				t.Fatalf("release with the token: released %v, conflict %v", released.Released, conflict != nil)
			}
		})
	}
}

// The incarnation itself: a renewal on the same account keeps it, a removal and a binding made again on the same
// account does not, nor a binding to another account.
func TestProvimuxSessionBornAcrossRemovals(t *testing.T) {
	cache := NewSessionCache(time.Hour)
	defer cache.Stop()
	born := func(key string) uint64 {
		cache.mu.RLock()
		defer cache.mu.RUnlock()
		return cache.entries[key].binding.provimuxBorn
	}
	cache.Set("conversation", "auth-a")
	first := born("conversation")
	if first == 0 {
		t.Fatal("no incarnation")
	}
	cache.Set("conversation", "auth-a")
	if _, ok := cache.GetAndRefresh("conversation"); !ok || born("conversation") != first {
		t.Fatalf("a renewal changed the incarnation: %d, then %d", first, born("conversation"))
	}
	cache.InvalidateSessions([]string{"conversation"})
	cache.Set("conversation", "auth-a")
	second := born("conversation")
	if second == first || second == 0 {
		t.Fatalf("made again after a removal: %d, before %d", second, first)
	}
	cache.Set("conversation", "auth-b")
	if third := born("conversation"); third == second || third == 0 {
		t.Fatalf("another account: %d, before %d", third, second)
	}
}
