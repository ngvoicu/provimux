package auth

import (
	"context"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// provimuxBindingClock advances the cache and the book together without waiting for cleanup.
func provimuxBindingClock(t *testing.T, cache *SessionCache) func(time.Duration) {
	t.Helper()
	start := time.Now()
	var elapsed atomic.Int64
	now := func() time.Time { return start.Add(time.Duration(elapsed.Load())) }
	cache.mu.Lock()
	cache.nowFunc = now
	cache.mu.Unlock()
	t.Cleanup(SetProvimuxSessionRouteClockForTest(now))
	return func(delta time.Duration) { elapsed.Add(int64(delta)) }
}

func requireProvimuxBindingToken(t *testing.T, show ProvimuxSessionRoute) string {
	t.Helper()
	if show.Conversation != "bound" || show.Binding == nil || *show.Binding == "" {
		t.Fatalf("expected a live binding with a token: %s", mustJSON(t, show))
	}
	return *show.Binding
}

func requireProvimuxReplacement(t *testing.T, f *provimuxSRFixture, scope string, header http.Header, body []byte, key, authID, stale string) {
	t.Helper()
	if got, ok := f.binding(key); !ok || got != authID {
		t.Fatalf("replacement account = %q, want %q", got, authID)
	}
	current := requireProvimuxBindingToken(t, f.book.Show(scope, header, body, provimuxSRModel))
	if current == stale {
		t.Fatal("replacement kept the old token")
	}
	released, conflict := f.book.Release(scope, header, body, provimuxSRModel, stale)
	if released.Released || conflict == nil || requireProvimuxBindingToken(t, *conflict) != current {
		t.Fatalf("stale release: %s, conflict: %s", mustJSON(t, released), mustJSON(t, conflict))
	}
	if after := requireProvimuxBindingToken(t, f.book.Show(scope, header, body, provimuxSRModel)); after != current {
		t.Fatal("stale release changed the replacement")
	}
}

func TestProvimuxSessionRouteExpectAfterUpstreamRemoval(t *testing.T) {
	for _, tc := range []struct {
		name             string
		delayed, partial bool
	}{
		{name: "immediate"},
		{name: "after TTL", delayed: true},
		{name: "surviving alias", partial: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fail := false
			f := newProvimuxSRFixture(t, "fill-first", false, func(_ context.Context, _ *Auth, _ cliproxyexecutor.Request) error {
				if fail {
					return &Error{HTTPStatus: http.StatusTooManyRequests, Message: "quota"}
				}
				return nil
			})
			advance := provimuxBindingClock(t, f.affinity.cache)
			f.coolHigh(30 * time.Minute)
			scope := provimuxSRScope("sk-client-one")
			header := http.Header{"X-Session-Affinity": {"failed-binding"}}
			var full, failing string
			var identity []byte
			if tc.partial {
				header = nil
				failing = `,"prompt_cache_key":"project-b"`
				full = failing + `,"conversation":"conv-b"`
				identity = []byte(`{"prompt_cache_key":"project-b","conversation":"conv-b"}`)
			}
			if err := f.turn(header, full, scope, nil); err != nil {
				t.Fatal(err)
			}
			key := f.book.Entries()[0].Key
			token := requireProvimuxBindingToken(t, f.book.Show(scope, header, identity, provimuxSRModel))
			var survivor string
			var survivorBorn uint64
			if tc.partial {
				aliases := f.aliasesOf(key)
				if len(aliases) != 2 {
					t.Fatalf("expected primary and fallback keys, got %v", aliases)
				}
				for _, alias := range aliases {
					if alias != key {
						survivor = alias
					}
				}
				retained, ok := provimuxSeamLookup(f.affinity, survivor)
				primary, _ := provimuxSeamLookup(f.affinity, key)
				if !ok || retained.Born == 0 || primary.Born == 0 || retained.Born == primary.Born {
					t.Fatal("expected distinct per-key incarnations")
				}
				survivorBorn = retained.Born
			}
			fail = true
			if err := f.turn(header, failing, scope, nil); err == nil {
				t.Fatal("expected quota failure")
			}
			fail = false
			if _, ok := f.binding(key); ok {
				t.Fatal("429 kept the primary binding")
			}
			if tc.partial {
				if got, ok := provimuxSeamLookup(f.affinity, survivor); !ok || got.Born != survivorBorn {
					t.Fatal("429 changed the surviving alias")
				}
			}
			if tc.delayed {
				advance(2 * f.affinity.cache.ttl)
			}
			expireSessionAffinityPriorityModelCooldown(t, f.m, f.low, provimuxSRModel)
			if err := f.turn(header, full, scope, nil); err != nil {
				t.Fatal(err)
			}
			requireProvimuxReplacement(t, f, scope, header, identity, key, f.low, token)
			if tc.partial {
				if got, ok := provimuxSeamLookup(f.affinity, survivor); !ok || got.Born != survivorBorn {
					t.Fatal("rebinding the primary key changed the surviving alias")
				}
			}
		})
	}
}

func TestProvimuxSessionRouteExpectAfterEviction(t *testing.T) {
	for _, tc := range []struct {
		name  string
		delay time.Duration
	}{
		{"immediate", 0},
		{"after TTL", 2 * time.Hour},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProvimuxSRFixture(t, "fill-first", false, nil)
			cache := f.affinity.cache
			cache.mu.Lock()
			cache.maxEntries = 1
			cache.mu.Unlock()
			advance := provimuxBindingClock(t, cache)
			scope := provimuxSRScope("sk-client-one")
			header := http.Header{"X-Session-Affinity": {"first-binding"}}
			if err := f.turn(header, "", scope, nil); err != nil {
				t.Fatal(err)
			}
			key := f.book.Entries()[0].Key
			token := requireProvimuxBindingToken(t, f.book.Show(scope, header, nil, provimuxSRModel))
			if err := f.turn(http.Header{"X-Session-Affinity": {"new-binding"}}, "", scope, nil); err != nil {
				t.Fatal(err)
			}
			if len(f.held([]string{key})) != 0 {
				t.Fatal("LRU did not evict the first binding")
			}
			advance(tc.delay)
			if err := f.turn(header, "", scope, nil); err != nil {
				t.Fatal(err)
			}
			requireProvimuxReplacement(t, f, scope, header, nil, key, f.high, token)
		})
	}
}

func TestProvimuxSessionRouteTouchKeepsToken(t *testing.T) {
	f := newProvimuxSRFixture(t, "fill-first", false, nil)
	cache := f.affinity.cache
	advance := provimuxBindingClock(t, cache)
	scope := provimuxSRScope("sk-client-one")
	header := http.Header{"X-Session-Affinity": {"touched-binding"}}
	if err := f.turn(header, "", scope, nil); err != nil {
		t.Fatal(err)
	}
	key := f.book.Entries()[0].Key
	first := f.book.Show(scope, header, nil, provimuxSRModel)
	token := requireProvimuxBindingToken(t, first)
	advance(3 * cache.ttl / 4)
	if !cache.Touch(key, f.high) {
		t.Fatal("Touch refused the live binding")
	}
	advance(cache.ttl / 2)
	if current := requireProvimuxBindingToken(t, f.book.Show(scope, header, nil, provimuxSRModel)); current != token {
		t.Fatal("Touch changed the token")
	}
	if err := f.turn(header, "", scope, nil); err != nil {
		t.Fatal(err)
	}
	after := f.book.Show(scope, header, nil, provimuxSRModel)
	if requireProvimuxBindingToken(t, after) != token || after.Bound.Since == nil || first.Bound.Since == nil || *after.Bound.Since != *first.Bound.Since {
		t.Fatal("renewing a continuously live binding changed its life")
	}
}

func TestProvimuxSessionRouteExpectAfterAccountRemoval(t *testing.T) {
	f := newProvimuxSRFixture(t, "fill-first", false, nil)
	scope := provimuxSRScope("sk-client-one")
	header := http.Header{"X-Session-Affinity": {"account-removal"}}
	if err := f.turn(header, "", scope, nil); err != nil {
		t.Fatal(err)
	}
	key := f.book.Entries()[0].Key
	token := requireProvimuxBindingToken(t, f.book.Show(scope, header, nil, provimuxSRModel))
	ctx := WithSkipPersist(t.Context())
	a := mustAuth(t, f.m, f.high)
	if _, err := f.m.Register(ctx, a); err != nil {
		t.Fatal(err)
	}
	if current := requireProvimuxBindingToken(t, f.book.Show(scope, header, nil, provimuxSRModel)); current != token {
		t.Fatal("registration changed a live binding's token")
	}
	f.m.Remove(ctx, f.high)
	if _, ok := f.binding(key); ok {
		t.Fatal("account removal kept its binding")
	}
	if _, err := f.m.Register(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err := f.turn(header, "", scope, nil); err != nil {
		t.Fatal(err)
	}
	requireProvimuxReplacement(t, f, scope, header, nil, key, f.high, token)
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
		return cache.entries[key].binding.provimuxKeyBorn[key]
	}
	cache.SetAliases("auth-a", "conversation", "alias")
	first := born("conversation")
	aliasBorn := born("alias")
	if first == 0 || aliasBorn == 0 || first == aliasBorn {
		t.Fatal("expected distinct per-key incarnations")
	}
	if !cache.Touch("alias", "auth-a") || born("alias") != aliasBorn || born("conversation") != first {
		t.Fatal("Touch changed a live key's incarnation")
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

func TestProvimuxSessionBornAntigravityPeerAccountChange(t *testing.T) {
	cache := NewSessionCache(time.Hour)
	t.Cleanup(cache.Stop)
	const firstKey = "antigravity::conversation::model-a"
	const peerKey = "antigravity::conversation::model-b"
	cache.setSessionAliases("auth-a", "antigravity", "conversation", firstKey)
	cache.setSessionAliases("auth-a", "antigravity", "conversation", peerKey)
	readPeer := func() sessionEntry {
		cache.mu.RLock()
		defer cache.mu.RUnlock()
		return cache.entries[peerKey]
	}
	before := readPeer()
	cache.setSessionAliases("auth-b", "antigravity", "conversation", firstKey)
	after := readPeer()
	if after.authID != "auth-b" || !after.expiresAt.Equal(before.expiresAt) {
		t.Fatal("expected the sibling model's binding to move without renewing its expiry")
	}
	if birth := after.binding.provimuxKeyBorn[peerKey]; birth == 0 || birth == before.binding.provimuxKeyBorn[peerKey] {
		t.Fatal("the moved peer kept the old incarnation")
	}
}

func TestProvimuxSessionBornOnSnapshotRestore(t *testing.T) {
	warm := pmxSelector(time.Hour, "")
	t.Cleanup(warm.Stop)
	fresh := pmxSelector(time.Hour, "")
	t.Cleanup(fresh.Stop)
	const primary = "mixed::pck:project::model"
	const alias = "mixed::conv:thread::model"
	warm.cache.setSessionAliases("auth-a", "mixed", "pck:project", primary, alias)
	if restored := pmxRestart(t, warm, fresh, time.Second, "auth-a"); restored.Sessions != 1 {
		t.Fatalf("restored %d groups, want 1", restored.Sessions)
	}
	first, okFirst := provimuxSeamLookup(fresh, primary)
	second, okSecond := provimuxSeamLookup(fresh, alias)
	if !okFirst || !okSecond || first.Born == 0 || second.Born == 0 || first.Born == second.Born {
		t.Fatal("snapshot restore did not assign distinct per-key incarnations")
	}
}
