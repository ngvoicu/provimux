package auth

import (
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// TestProvimuxSessionRouteSeam is the pin of section 7.3 (rows 2 and 3): for each kind of identity of section 4.2,
// under each strategy, on one provider and on two, a conversation that bound to the lower account while the higher
// one cooled is noted under the key upstream's cache holds; the show names it from the headers and body a turn
// carries; the release leaves no key of it in the cache; and the next turn binds at the highest available priority.
func TestProvimuxSessionRouteSeam(t *testing.T) {
	scope := provimuxSRScope("sk-client-one")
	for _, strategy := range []string{"round-robin", "fill-first", "weighted-round-robin"} {
		for _, mixed := range []bool{false, true} {
			for _, kind := range provimuxSRKinds {
				name := strategy + "/single/" + kind.name
				if mixed {
					name = strategy + "/mixed/" + kind.name
				}
				t.Run(name, func(t *testing.T) {
					f := newProvimuxSRFixture(t, strategy, mixed, nil)
					f.coolHigh(30 * time.Minute)
					if errTurn := f.turn(kind.header, kind.body, scope, nil); errTurn != nil {
						t.Fatalf("turn: %v", errTurn)
					}
					entries := f.book.Entries()
					if len(entries) != 1 {
						t.Fatalf("book has %d entries, want 1: %+v", len(entries), entries)
					}
					entry := entries[0]
					if authID, ok := f.binding(entry.Key); !ok || authID != f.low || entry.Current != f.low {
						t.Fatalf("book key %q: cache holds %q (%v), book says %q; want both %q", entry.Key, authID, ok, entry.Current, f.low)
					}
					if (entry.Parent != "") != kind.subagent {
						t.Fatalf("parent %q, want sub-agent %v", entry.Parent, kind.subagent)
					}

					show := f.book.Show(scope, kind.header, []byte(kind.identity), provimuxSRModel)
					if show.Conversation != "bound" || show.Bound == nil || show.Bound.Route.Priority != 5 || show.Bound.Origin != "first" {
						t.Fatalf("show: %s", mustJSON(t, show))
					}
					if !show.Position.BelowFirst || show.Position.HigherPriorityFree || show.Subagent != kind.subagent || show.WebsocketMayHold != kind.codex {
						t.Fatalf("show position or flags: %s", mustJSON(t, show))
					}

					aliases := f.aliasesOf(entry.Key)
					if strings.Contains(kind.name, "two aliases") && len(aliases) != 2 {
						t.Fatalf("group %v, want two aliases", aliases)
					}
					expireSessionAffinityPriorityModelCooldown(t, f.m, f.high, provimuxSRModel)
					show = f.book.Show(scope, kind.header, []byte(kind.identity), provimuxSRModel)
					if !show.Position.HigherPriorityFree || len(show.First) != 1 || show.First[0].Priority != 10 {
						t.Fatalf("show after recovery: %s", mustJSON(t, show))
					}
					released, conflict := f.book.Release(scope, kind.header, []byte(kind.identity), provimuxSRModel, *show.Binding)
					if conflict != nil || !released.Released || released.Was == nil || released.Was.Priority != 5 || len(released.Next) != 1 || released.Next[0].Priority != 10 {
						t.Fatalf("release: %s %s", mustJSON(t, released), mustJSON(t, conflict))
					}
					if keys := f.held(aliases); len(keys) != 0 {
						t.Fatalf("cache still holds %v after the release", keys)
					}

					if errTurn := f.turn(kind.header, kind.body, scope, nil); errTurn != nil {
						t.Fatalf("turn after release: %v", errTurn)
					}
					if authID, ok := f.binding(entry.Key); !ok || authID != f.high {
						t.Fatalf("after the release the next turn bound %q (%v), want the first route %q", authID, ok, f.high)
					}
					show = f.book.Show(scope, kind.header, []byte(kind.identity), provimuxSRModel)
					if show.Bound == nil || show.Bound.Origin != "first" || show.Bound.Route.Priority != 10 || show.Position.BelowFirst {
						t.Fatalf("show after the next turn: %s", mustJSON(t, show))
					}
				})
			}
		}
	}
}

// TestProvimuxSessionRouteResultKeys settles I1: the result every hook receives carries the keys Pick wrote, on the
// non-streaming, streaming and counting paths; and where the keys are missing the seam derives them as OnResult does
// and the book notes a binding only when upstream's cache holds that key for the account that answered.
func TestProvimuxSessionRouteResultKeys(t *testing.T) {
	f := newProvimuxSRFixture(t, "round-robin", true, nil)
	var got []Result
	remove := f.m.AddHook(provimuxSRHook(func(res Result) { got = append(got, res) }))
	defer remove()
	header := http.Header{"X-Session-Affinity": {"keys-0001"}}
	payload := []byte(`{"model":"` + provimuxSRModel + `","messages":[{"role":"user","content":"hi"}]}`)
	opts := cliproxyexecutor.Options{Headers: header, OriginalRequest: payload, SourceFormat: sdktranslator.FormatOpenAI}
	req := cliproxyexecutor.Request{Model: provimuxSRModel, Payload: payload}
	if _, err := f.m.Execute(context.Background(), f.providers, req, opts); err != nil {
		t.Fatal(err)
	}
	stream, err := f.m.ExecuteStream(context.Background(), f.providers, req, opts)
	if err != nil {
		t.Fatal(err)
	}
	for range stream.Chunks {
	}
	if _, err := f.m.ExecuteCount(context.Background(), f.providers, req, opts); err != nil {
		t.Fatal(err)
	}
	// The stream's result is recorded by the goroutine that closes Chunks, before it closes them.
	if len(got) != 3 {
		t.Fatalf("hook saw %d results, want 3", len(got))
	}
	for i, res := range got {
		key, ok := provimuxSeamResultKey(res)
		if !ok || key.Derived {
			t.Fatalf("result %d: keys not as Pick wrote them: %+v %v", i, key, ok)
		}
		if authID, bound := f.binding(key.Key); !bound || authID != res.AuthID {
			t.Fatalf("result %d: key %q holds %q (%v), result is %q", i, key.Key, authID, bound, res.AuthID)
		}
		if res.Provider == key.Provider {
			t.Fatalf("result %d: the result's provider %q is the key's: the derivation test below would not tell", i, res.Provider)
		}
	}

	// Keys lost: OnResult's derivation takes the result's own provider, which is not the key Pick made ("mixed"),
	// so the cache does not hold it and the book notes no binding, only the caller.
	stripped := got[0]
	stripped.Options.Metadata = map[string]any{cliproxyexecutor.CallerScopeMetadataKey: "scope-lost"}
	key, ok := provimuxSeamResultKey(stripped)
	if !ok || !key.Derived || key.Provider != stripped.Provider {
		t.Fatalf("derived key: %+v %v", key, ok)
	}
	book := NewProvimuxSessionBook(f.m)
	book.OnResult(context.Background(), stripped)
	entries := book.Entries()
	if len(entries) != 1 || entries[0].Current != "" || !entries[0].hasScope("scope-lost") {
		t.Fatalf("a derived key the cache does not hold noted %+v", entries)
	}

	// Keys lost on a binding made under the result's own provider (and, since 8.1.10, the request's caller scope): the
	// derived key is upstream's, and it is noted.
	scoped := cliproxyexecutor.Options{Headers: header, Metadata: map[string]any{cliproxyexecutor.CallerScopeMetadataKey: "scope-lost"}}
	if _, errPick := f.affinity.Pick(context.Background(), stripped.Provider, provimuxSRModel, scoped, []*Auth{mustAuth(t, f.m, stripped.AuthID)}); errPick != nil {
		t.Fatal(errPick)
	}
	book = NewProvimuxSessionBook(f.m)
	book.OnResult(context.Background(), stripped)
	entries = book.Entries()
	if len(entries) != 1 || entries[0].Current != stripped.AuthID || entries[0].Key != key.Key {
		t.Fatalf("a derived key the cache holds was not noted: %+v", entries)
	}
}

// TestProvimuxSessionRouteInFlight is row 4: an answer in flight at a release finishes where it started; its success
// does not bring the binding back, and its failure does not remove the newer binding the next turn made.
func TestProvimuxSessionRouteInFlight(t *testing.T) {
	for _, outcome := range []string{"success", "failure"} {
		t.Run(outcome, func(t *testing.T) {
			entered := make(chan string, 1)
			gate := make(chan error)
			call := func(_ context.Context, auth *Auth, req cliproxyexecutor.Request) error {
				if !strings.Contains(string(req.Payload), `"hold":true`) || !strings.Contains(auth.ID, "low") {
					return nil
				}
				entered <- auth.ID
				return <-gate
			}
			f := newProvimuxSRFixture(t, "round-robin", false, call)
			scope := provimuxSRScope("sk-client-one")
			header := http.Header{"X-Session-Affinity": {"flight-0001"}}
			f.coolHigh(30 * time.Minute)
			if err := f.turn(header, "", scope, nil); err != nil {
				t.Fatal(err)
			}
			key := f.book.Entries()[0].Key

			done := make(chan error, 1)
			go func() { done <- f.turn(header, `,"hold":true`, scope, nil) }()
			if got := <-entered; got != f.low {
				t.Fatalf("held answer is on %q, want %q", got, f.low)
			}
			// The answer is in flight on low. Release now.
			if released, conflict := f.book.Release(scope, header, nil, provimuxSRModel, ""); conflict != nil || !released.Released {
				t.Fatalf("release: %+v %+v", released, conflict)
			}
			if _, ok := f.binding(key); ok {
				t.Fatal("binding still there after the release")
			}

			if outcome == "success" {
				gate <- nil
				if err := <-done; err != nil {
					t.Fatalf("held answer: %v", err)
				}
				if authID, ok := f.binding(key); ok {
					t.Fatalf("the held answer's success brought the binding back to %q", authID)
				}
				if show := f.book.Show(scope, header, nil, provimuxSRModel); show.Conversation != "not-bound" {
					t.Fatalf("show after the held success: %s", mustJSON(t, show))
				}
				return
			}
			// A newer binding: the high account is free again and the next turn binds there.
			expireSessionAffinityPriorityModelCooldown(t, f.m, f.high, provimuxSRModel)
			if err := f.turn(header, "", scope, nil); err != nil {
				t.Fatal(err)
			}
			if authID, _ := f.binding(key); authID != f.high {
				t.Fatalf("newer binding on %q, want %q", authID, f.high)
			}
			gate <- &Error{HTTPStatus: http.StatusTooManyRequests, Message: "quota"}
			<-done // it may retry on another account; either way it ends
			if authID, ok := f.binding(key); !ok || authID != f.high {
				t.Fatalf("after the held failure the binding is %q (%v), want the newer %q", authID, ok, f.high)
			}
		})
	}
}

// TestProvimuxSessionRoutePinnedFollowUpRebinds pins I3 as upstream does it today: a follow-up turn pinned to its
// login, as on an open Codex WebSocket, still asks the selector, and after a
// release it binds the conversation to the pinned login again. So a release holds only once that connection is closed.
// Row 13 as decided: after a release and a closed socket, the next connection's first turn binds at the first route.
// If this test fails at a sync, upstream changed how pinned turns bind: correct the contract's websocket_may_hold.
func TestProvimuxSessionRoutePinnedFollowUpRebinds(t *testing.T) {
	f := newProvimuxSRFixture(t, "round-robin", false, nil)
	scope := provimuxSRScope("sk-client-one")
	header := http.Header{"Session-Id": {"ws-0001"}}
	f.coolHigh(30 * time.Minute)
	if err := f.turn(header, "", scope, nil); err != nil {
		t.Fatal(err)
	}
	key := f.book.Entries()[0].Key
	expireSessionAffinityPriorityModelCooldown(t, f.m, f.high, provimuxSRModel)
	show := f.book.Show(scope, header, nil, provimuxSRModel)
	if !show.WebsocketMayHold {
		t.Fatalf("a conversation named by Codex headers must say websocket_may_hold: %s", mustJSON(t, show))
	}
	if released, _ := f.book.Release(scope, header, nil, provimuxSRModel, ""); !released.Released || !released.WebsocketMayHold {
		t.Fatalf("release: %s", mustJSON(t, released))
	}

	// The socket is still open: its next turn is pinned to the login that served it.
	if err := f.turn(header, "", scope, map[string]any{cliproxyexecutor.PinnedAuthMetadataKey: f.low}); err != nil {
		t.Fatal(err)
	}
	if authID, ok := f.binding(key); !ok || authID != f.low {
		t.Fatalf("pinned follow-up: binding %q (%v); upstream re-binds to the pinned login %q today", authID, ok, f.low)
	}

	// Released again, then the socket closes: the next connection's first turn is not pinned and binds at the first route.
	if released, _ := f.book.Release(scope, header, nil, provimuxSRModel, ""); !released.Released {
		t.Fatalf("second release: %s", mustJSON(t, released))
	}
	if err := f.turn(header, "", scope, nil); err != nil {
		t.Fatal(err)
	}
	if authID, ok := f.binding(key); !ok || authID != f.high {
		t.Fatalf("first turn of the next connection bound %q (%v), want the first route %q", authID, ok, f.high)
	}
}

// TestProvimuxSessionRouteNotRunning: with session affinity off, in Home mode, or under a plugin scheduler, the book
// notes nothing, and both answers say why: affinity off, home or not-supported, nothing bound, nothing released.
func TestProvimuxSessionRouteNotRunning(t *testing.T) {
	scope := provimuxSRScope("sk-client-one")
	header := http.Header{"X-Session-Affinity": {"idle-0001"}}
	for _, mode := range []string{"off", "home", "not-supported"} {
		t.Run(mode, func(t *testing.T) {
			f := newProvimuxSRFixture(t, "round-robin", false, nil)
			switch mode {
			case "off":
				f.m.SetSelector(&RoundRobinSelector{})
			case "home":
				cfg := &internalconfig.Config{}
				cfg.Home.Enabled = true
				f.m.runtimeConfig.Store(cfg)
			case "not-supported":
				f.m.SetPluginScheduler(provimuxSRScheduler{})
			}
			if mode != "home" {
				_ = f.turn(header, "", scope, nil)
			} else {
				// Home dispatches remotely; a result reported as Home's still reaches the hooks.
				f.book.OnResult(context.Background(), Result{AuthID: f.low, Provider: f.providers[0], Model: provimuxSRModel, Success: true,
					Options: cliproxyexecutor.Options{Headers: header, Metadata: map[string]any{cliproxyexecutor.CallerScopeMetadataKey: scope}}})
			}
			if entries := f.book.Entries(); len(entries) != 0 {
				t.Fatalf("book noted %+v", entries)
			}
			show := f.book.Show(scope, header, nil, provimuxSRModel)
			if show.Affinity != mode || show.Conversation != "not-bound" || show.Binding != nil || show.Bound != nil || show.Position != nil || len(show.First) != 0 || show.Rule.InEffect {
				t.Fatalf("show: %s", mustJSON(t, show))
			}
			released, conflict := f.book.Release(scope, header, nil, provimuxSRModel, "b.aaaaaaaaaaaaaaaa")
			if conflict != nil || released.Affinity != mode || released.Released || released.Conversation != "not-bound" || released.Was != nil || len(released.Next) != 0 {
				t.Fatalf("release: %s", mustJSON(t, released))
			}
		})
	}
}
