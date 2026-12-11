package auth

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// Provimux: the tests of a client's show and release (.github/provimux/design/session-route.md 12, rows 2, 3, 4 and 13,
// and the points I1 and I3 of section 14). Every account, key and session here is invented, and every executor is a
// stand-in in this process: nothing is sent anywhere. No test sleeps: an ordering is made by channels at the point of
// the race, and every time is taken from the clock the test sets or from the entry upstream made.

// TestProvimuxSessionRouteHigherPriorityFreeAt: every show answers from the state
// at that moment, on the clock the test sets. Before the recorded cooldown of the higher account ends, no higher route
// is free and higher_priority_free_at is that end (the earliest of two); after it, one is free and the time is null.
// The show changes nothing: the binding's expiry and the book are the same after it.
func TestProvimuxSessionRouteHigherPriorityFreeAt(t *testing.T) {
	f := newProvimuxSRFixture(t, "round-robin", false, nil)
	// A second higher account, of priority 8, that serves the name too, cooled for longer.
	second := &Auth{ID: f.high + "-second", Provider: f.providers[0], Status: StatusActive, Attributes: map[string]string{"priority": "8", "api_key": "sk-sr-second"}}
	if _, err := f.m.Register(WithSkipPersist(context.Background()), second); err != nil {
		t.Fatal(err)
	}
	registry.GetGlobalRegistry().RegisterClient(second.ID, second.Provider, []*registry.ModelInfo{{ID: provimuxSRModel}})
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(second.ID) })
	retryAfter := 2 * time.Hour
	f.m.MarkResult(context.Background(), Result{AuthID: second.ID, Provider: second.Provider, Model: provimuxSRModel, Success: false,
		Error: &Error{HTTPStatus: http.StatusTooManyRequests, Message: "quota"}, RetryAfter: &retryAfter})
	highEnd := f.coolHigh(30 * time.Minute)

	scope := provimuxSRScope("sk-client-one")
	header := http.Header{"X-Session-Affinity": {"free-at-0001"}}
	if err := f.turn(header, "", scope, nil); err != nil {
		t.Fatal(err)
	}
	key := f.book.Entries()[0].Key
	before, _ := provimuxSeamLookup(f.affinity, key)
	entriesBefore := f.book.Entries()

	restore := SetProvimuxSessionRouteClockForTest(func() time.Time { return highEnd.Add(-time.Second) })
	defer restore()
	show := f.book.Show(scope, header, nil, provimuxSRModel)
	if show.Position == nil || show.Position.HigherPriorityFree || show.Position.HigherPriorityFreeAt == nil || *show.Position.HigherPriorityFreeAt != provimuxTime(highEnd) {
		t.Fatalf("one second before the cooldown ends: %s, want free at %s", mustJSON(t, show), provimuxTime(highEnd))
	}
	if len(show.First) != 1 || show.First[0].Priority != 5 {
		t.Fatalf("first routes while both higher accounts cool: %s", mustJSON(t, show.First))
	}

	SetProvimuxSessionRouteClockForTest(func() time.Time { return highEnd.Add(time.Second) })
	show = f.book.Show(scope, header, nil, provimuxSRModel)
	if show.Position == nil || !show.Position.HigherPriorityFree || show.Position.HigherPriorityFreeAt != nil {
		t.Fatalf("one second after the cooldown ends: %s", mustJSON(t, show))
	}
	if len(show.First) != 1 || show.First[0].Priority != 10 {
		t.Fatalf("first routes after the cooldown ends: %s", mustJSON(t, show.First))
	}

	after, _ := provimuxSeamLookup(f.affinity, key)
	if !after.ExpiresAt.Equal(before.ExpiresAt) || after.AuthID != before.AuthID {
		t.Fatalf("the show moved the binding: %+v -> %+v", before, after)
	}
	if mustJSON(t, f.book.Entries()) != mustJSON(t, entriesBefore) {
		t.Fatal("the show changed the book")
	}
}

// TestProvimuxSessionRouteShowsFallback: a conversation that fell over from the higher account to the lower one is
// shown as such, with the route it fell from and when, on the clock the test sets. The show gives no cache (the object
// is withdrawn, design section 15) and the rule as not in effect, with no time.
func TestProvimuxSessionRouteShowsFallback(t *testing.T) {
	fail := make(chan struct{}, 1)
	call := func(_ context.Context, auth *Auth, _ cliproxyexecutor.Request) error {
		if strings.Contains(auth.ID, "high") {
			select {
			case <-fail:
				return &Error{HTTPStatus: http.StatusTooManyRequests, Message: "quota"}
			default:
			}
		}
		return nil
	}
	f := newProvimuxSRFixture(t, "round-robin", false, call)
	scope := provimuxSRScope("sk-client-one")
	header := http.Header{"X-Session-Affinity": {"fell-0001"}}
	base := time.Now()
	restore := SetProvimuxSessionRouteClockForTest(func() time.Time { return base })
	defer restore()
	if err := f.turn(header, "", scope, nil); err != nil {
		t.Fatal(err)
	}
	SetProvimuxSessionRouteClockForTest(func() time.Time { return base.Add(10 * time.Minute) })
	fail <- struct{}{}
	if err := f.turn(header, "", scope, nil); err != nil {
		t.Fatal(err)
	}
	key := f.book.Entries()[0].Key
	if authID, _ := f.binding(key); authID != f.low {
		t.Fatalf("after the failover the binding is %q, want %q", authID, f.low)
	}
	SetProvimuxSessionRouteClockForTest(func() time.Time { return base.Add(20 * time.Minute) })
	show := f.book.Show(scope, header, nil, provimuxSRModel)
	if show.Bound == nil || show.Bound.Origin != "fallback" || show.Bound.FellBackFrom == nil || show.Bound.FellBackFrom.Priority != 10 ||
		show.Bound.Since == nil || *show.Bound.Since != provimuxTime(base.Add(10*time.Minute)) || show.Bound.FellBackAt == nil || *show.Bound.FellBackAt != *show.Bound.Since {
		t.Fatalf("fell back: %s", mustJSON(t, show))
	}
	raw := mustJSON(t, show)
	if strings.Contains(raw, `"cache"`) || !strings.Contains(raw, `"rule":{"in_effect":false,"cold_after_s":null}`) {
		t.Fatalf("cache or rule: %s", raw)
	}
}

// TestProvimuxSessionRouteStrict: a key sees and releases only conversations it was seen using since the start.
// Another key's conversation and one that does not exist get the same answer,
// and a release by another key removes nothing.
func TestProvimuxSessionRouteStrict(t *testing.T) {
	f := newProvimuxSRFixture(t, "round-robin", false, nil)
	restore := SetProvimuxSessionRouteClockForTest(func() time.Time { return time.Unix(0, 0).Add(1000 * time.Hour) })
	defer restore()
	owner, other := provimuxSRScope("sk-client-one"), provimuxSRScope("sk-client-two")
	header := http.Header{"X-Session-Id": {"main"}}
	if err := f.turn(header, "", owner, nil); err != nil {
		t.Fatal(err)
	}
	key := f.book.Entries()[0].Key

	theirs := mustJSON(t, f.book.Show(other, header, nil, provimuxSRModel))
	none := mustJSON(t, f.book.Show(other, http.Header{"X-Session-Id": {"never-used"}}, nil, provimuxSRModel))
	noKey := mustJSON(t, f.book.Show("", header, nil, provimuxSRModel))
	if theirs != none || theirs != noKey || !strings.Contains(theirs, `"conversation":"not-seen"`) {
		t.Fatalf("another key's conversation:\n%s\nnone:\n%s\nno key:\n%s", theirs, none, noKey)
	}
	releasedTheirs, _ := f.book.Release(other, header, nil, provimuxSRModel, "")
	releasedNone, _ := f.book.Release(other, http.Header{"X-Session-Id": {"never-used"}}, nil, provimuxSRModel, "")
	if mustJSON(t, releasedTheirs) != mustJSON(t, releasedNone) || releasedTheirs.Released || releasedTheirs.Conversation != "not-seen" {
		t.Fatalf("release by another key: %s / %s", mustJSON(t, releasedTheirs), mustJSON(t, releasedNone))
	}
	if authID, ok := f.binding(key); !ok || authID == "" {
		t.Fatal("another key's release removed the binding")
	}

	// Once the other key uses the conversation, it may see and release it too (one binding, two scopes).
	if err := f.turn(header, "", other, nil); err != nil {
		t.Fatal(err)
	}
	if show := f.book.Show(other, header, nil, provimuxSRModel); show.Conversation != "bound" {
		t.Fatalf("after its own turn: %s", mustJSON(t, show))
	}
	// Releasing twice: the second is not an error.
	if released, _ := f.book.Release(owner, header, nil, provimuxSRModel, ""); !released.Released {
		t.Fatalf("first release: %s", mustJSON(t, released))
	}
	if released, _ := f.book.Release(owner, header, nil, provimuxSRModel, ""); released.Released || released.Conversation != "not-bound" || released.Was != nil {
		t.Fatalf("second release: %s", mustJSON(t, released))
	}
}

// TestProvimuxSessionRouteExpect: the token names one life of the binding (design section 4.5): the same through
// shows and turns on that binding; released and made again, even on the same account, another, and the older token is
// refused (409) and releases nothing. The current token releases.
func TestProvimuxSessionRouteExpect(t *testing.T) {
	f := newProvimuxSRFixture(t, "round-robin", false, nil)
	clock := time.Now()
	restore := SetProvimuxSessionRouteClockForTest(func() time.Time { return clock })
	defer restore()
	scope := provimuxSRScope("sk-client-one")
	header := http.Header{"X-Session-Affinity": {"expect-0001"}}
	if err := f.turn(header, "", scope, nil); err != nil {
		t.Fatal(err)
	}
	first := *f.book.Show(scope, header, nil, provimuxSRModel).Binding
	clock = clock.Add(time.Minute)
	SetProvimuxSessionRouteClockForTest(func() time.Time { return clock })
	if err := f.turn(header, "", scope, nil); err != nil {
		t.Fatal(err)
	}
	key := f.book.Entries()[0].Key
	if again := *f.book.Show(scope, header, nil, provimuxSRModel).Binding; again != first {
		t.Fatalf("a turn on the same binding changed its token: %s -> %s", first, again)
	}
	if released, _ := f.book.Release(scope, header, nil, provimuxSRModel, ""); !released.Released {
		t.Fatal("release")
	}
	clock = clock.Add(time.Minute)
	SetProvimuxSessionRouteClockForTest(func() time.Time { return clock })
	if err := f.turn(header, "", scope, nil); err != nil {
		t.Fatal(err)
	}
	released, conflict := f.book.Release(scope, header, nil, provimuxSRModel, first)
	if conflict == nil || conflict.Conversation != "bound" || released.Released {
		t.Fatalf("stale token: release %s conflict %s", mustJSON(t, released), mustJSON(t, conflict))
	}
	if _, ok := f.binding(key); !ok {
		t.Fatal("a refused release removed the binding")
	}
	for _, other := range []string{" ", "b.x", "not a token"} {
		if released, conflict := f.book.Release(scope, header, nil, provimuxSRModel, other); conflict == nil || released.Released {
			t.Fatalf("expect %q: release %s conflict %s", other, mustJSON(t, released), mustJSON(t, conflict))
		}
	}
	if released, conflict = f.book.Release(scope, header, nil, provimuxSRModel, *conflict.Binding); conflict != nil || !released.Released {
		t.Fatalf("release with the current token: %s %s", mustJSON(t, released), mustJSON(t, conflict))
	}
}

func TestProvimuxSessionRouteExpectAcrossExpiry(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cleanup bool
	}{
		{"before cleanup", false},
		{"after cleanup", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newProvimuxSRFixture(t, "fill-first", false, nil)
			advance := provimuxBindingClock(t, f.affinity.cache)
			scope := provimuxSRScope("sk-client-one")
			header := http.Header{"X-Session-Affinity": {"expiry-0001"}}
			if err := f.turn(header, "", scope, nil); err != nil {
				t.Fatal(err)
			}
			key := f.book.Entries()[0].Key
			token := requireProvimuxBindingToken(t, f.book.Show(scope, header, nil, provimuxSRModel))
			cache := f.affinity.cache
			advance(2 * cache.ttl)
			if tc.cleanup {
				cache.cleanup()
			}
			if stored := len(f.held([]string{key})) == 1; stored == tc.cleanup {
				t.Fatalf("expired entry physically present: %v (cleanup: %v)", stored, tc.cleanup)
			}
			if _, ok := f.binding(key); ok {
				t.Fatal("expired binding was still live")
			}
			if err := f.turn(header, "", scope, nil); err != nil {
				t.Fatal(err)
			}
			requireProvimuxReplacement(t, f, scope, header, nil, key, f.high, token)
		})
	}
}

// TestProvimuxSessionRouteReleaseComparesAccount: a binding that moved to another account between the judgement and
// the removal is left (never a wrong release); without expect the release looks again and removes what is bound now.
func TestProvimuxSessionRouteReleaseComparesAccount(t *testing.T) {
	f := newProvimuxSRFixture(t, "round-robin", false, nil)
	scope := provimuxSRScope("sk-client-one")
	header := http.Header{"X-Session-Affinity": {"moved-0001"}}
	if err := f.turn(header, "", scope, nil); err != nil {
		t.Fatal(err)
	}
	key := f.book.Entries()[0].Key
	token := *f.book.Show(scope, header, nil, provimuxSRModel).Binding
	moved := false
	provimuxSeamBeforeRemove = func() {
		if moved {
			return
		}
		moved = true
		f.affinity.cache.SetAliases(f.low, key)
	}
	defer func() { provimuxSeamBeforeRemove = nil }()
	if released, conflict := f.book.Release(scope, header, nil, provimuxSRModel, token); conflict == nil || released.Released {
		t.Fatalf("a binding moved in between: release %s conflict %s", mustJSON(t, released), mustJSON(t, conflict))
	}
	if authID, _ := f.binding(key); authID != f.low {
		t.Fatalf("the moved binding is %q, want it left on %q", authID, f.low)
	}
	onLow := func(b provimuxSeamBinding) bool { return b.AuthID == f.low }
	if !provimuxSeamRelease(f.affinity, key, onLow) || provimuxSeamRelease(f.affinity, key, onLow) {
		t.Fatal("seam release: removes once, then nothing")
	}
}

// TestProvimuxSessionRouteRouteFields is row 6 at this level: a route holds exactly the fields of a row of
// GET /v1/models?include=entries (the handler's own test compares the JSON of the two answers).
func TestProvimuxSessionRouteRouteFields(t *testing.T) {
	auth := &Auth{ID: "sr-route-fields", Provider: "claude", Status: StatusActive, Attributes: map[string]string{"priority": "3", "api_key": "sk-x", "base_url": "https://api.example.test:8443/v1?q=1"}}
	registry.GetGlobalRegistry().RegisterClient(auth.ID, auth.Provider, []*registry.ModelInfo{{ID: "sr-route-fields-model"}})
	t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(auth.ID) })
	if raw := mustJSON(t, provimuxRouteOf(auth, "sr-route-fields-model")); raw != `{"provider":"claude","kind":"apikey","priority":3,"host":"api.example.test"}` {
		t.Fatalf("route: %s", raw)
	}
	// An account the list does not show for the name (it does not serve it, or it is disabled): nothing of it.
	if raw := mustJSON(t, provimuxRouteOf(auth, "another-model")); raw != `{"listed":false}` {
		t.Fatalf("unlisted route: %s", raw)
	}
	auth.Disabled = true
	if raw := mustJSON(t, provimuxRouteOf(auth, "sr-route-fields-model")); raw != `{"listed":false}` {
		t.Fatalf("disabled route: %s", raw)
	}
	var back ProvimuxRoute
	if err := json.Unmarshal([]byte(`{"listed":false}`), &back); err != nil || !back.Unlisted {
		t.Fatalf("read back: %+v %v", back, err)
	}
}
