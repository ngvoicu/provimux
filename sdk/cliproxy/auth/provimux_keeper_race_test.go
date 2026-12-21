package auth

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/origin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	executor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/httptransport"
)

type keeperRoundTripFunc func(*http.Request) (*http.Response, error)

func (f keeperRoundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

type keeperTestExecutor struct {
	provider    string
	foreign     bool
	mu          sync.RWMutex
	prepareFn   func(context.Context, *Auth) (*Auth, error)
	wireFn      func(context.Context, *Auth, executor.Request, executor.Options) *keeperpin.Wire
	beforeAdmit func(context.Context, *Auth, *keeperpin.Attempt)
	afterAdmit  func(context.Context, *Auth, *keeperpin.Attempt, bool) (executor.Response, error)
	sentModel   func(executor.Request, *keeperpin.Wire) string
	host        string
	sends       atomic.Int64
	execCalls   atomic.Int64
	lastAuthID  atomic.Value
}

func (e *keeperTestExecutor) Identifier() string { return e.provider }

func (e *keeperTestExecutor) PrepareRequest(_ context.Context, _ *http.Request, _ *Auth) error {
	return nil
}

func (e *keeperTestExecutor) ShouldPrepareRequestAuth(_ *Auth) bool {
	e.mu.RLock()
	fn := e.prepareFn
	e.mu.RUnlock()
	return fn != nil
}

func (e *keeperTestExecutor) PrepareRequestAuth(ctx context.Context, a *Auth) (*Auth, error) {
	e.mu.RLock()
	fn := e.prepareFn
	e.mu.RUnlock()
	if fn != nil {
		return fn(ctx, a)
	}
	return a, nil
}

func (e *keeperTestExecutor) HttpRequest(_ context.Context, _ *Auth, _ *http.Request) (*http.Response, error) {
	return nil, errors.New("unexpected HttpRequest")
}

func (e *keeperTestExecutor) Refresh(_ context.Context, a *Auth) (*Auth, error) {
	return a, nil
}

func (e *keeperTestExecutor) CountTokens(_ context.Context, _ *Auth, _ executor.Request, _ executor.Options) (executor.Response, error) {
	return executor.Response{}, nil
}

func (e *keeperTestExecutor) ExecuteStream(_ context.Context, _ *Auth, _ executor.Request, _ executor.Options) (*executor.StreamResult, error) {
	return nil, errors.New("unexpected ExecuteStream")
}

func (e *keeperTestExecutor) Execute(ctx context.Context, a *Auth, req executor.Request, opts executor.Options) (executor.Response, error) {
	e.execCalls.Add(1)
	e.lastAuthID.Store(a.ID)

	attempt := keeperpin.CurrentAttempt(ctx)
	e.mu.RLock()
	wireFn := e.wireFn
	beforeAdmit := e.beforeAdmit
	afterAdmit := e.afterAdmit
	sentModelFn := e.sentModel
	host := e.host
	e.mu.RUnlock()

	if beforeAdmit != nil {
		beforeAdmit(ctx, a, attempt)
	}

	wire := &keeperpin.Wire{
		Model:  req.Model,
		Host:   host,
		Signer: "signer-1",
		Terms:  keeperpin.Terms{Retention: "5m"},
	}
	if wireFn != nil {
		wire = wireFn(ctx, a, req, opts)
	}

	if attempt == nil || attempt.Admit == nil {
		return executor.Response{}, keeperpin.ErrRefused
	}
	admitted := attempt.Admit(wire)
	if !admitted {
		return executor.Response{}, keeperpin.ErrRefused
	}
	attempt.Wire = wire

	if afterAdmit != nil {
		return afterAdmit(ctx, a, attempt, admitted)
	}

	// Only after Admit returns true does the transport boundary send upstream.
	e.sends.Add(1)
	sendModel := wire.Model
	if sentModelFn != nil {
		sendModel = sentModelFn(req, wire)
	}
	if host == "" {
		host = "api.anthropic.com"
	}
	body := []byte(fmt.Sprintf(`{"model":%q}`, sendModel))
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://"+host+"/v1/messages", bytes.NewReader(body))
	if err != nil {
		return executor.Response{}, err
	}
	httpReq.Header.Set("Content-Type", "application/json")
	client := httptransport.Decorate(ctx, &http.Client{
		Transport: keeperRoundTripFunc(func(_ *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": []string{"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"msg_1","type":"message"}`)),
			}, nil
		}),
	})
	resp, err := client.Do(httpReq)
	if err != nil {
		return executor.Response{}, err
	}
	defer func() { _ = resp.Body.Close() }()
	executor.MarkUpstreamAttempt(ctx)
	wire.ValidTerminal.Store(true)
	return executor.Response{
		Payload: []byte(`{"id":"msg_1","type":"message"}`),
		Headers: resp.Header.Clone(),
	}, nil
}

type keeperRaceFixture struct {
	t         *testing.T
	manager   *Manager
	vouch     atomic.Bool
	entryName atomic.Value
}

func newKeeperRaceFixture(t *testing.T) *keeperRaceFixture {
	t.Helper()
	f := &keeperRaceFixture{
		t:       t,
		manager: NewManager(nil, nil, nil),
	}
	f.vouch.Store(true)
	f.entryName.Store("entry-default")

	prevAnswered := logging.SetProvimuxAnsweredBy(true)
	SetProvimuxMarkerKey([]byte("keeper-pin-race-test-marker-key-32b"))
	restoreShipped := origin.ShippedGatewayForTests(true)
	prevEntry := provimuxAnswerEntry.Swap(&provimuxEntryHooks{
		kind: func(exec ProviderExecutor) string {
			if te, ok := exec.(*keeperTestExecutor); ok && !te.foreign {
				return te.provider
			}
			return ""
		},
		own: func(exec ProviderExecutor) bool {
			if te, ok := exec.(*keeperTestExecutor); ok {
				return !te.foreign
			}
			return false
		},
		vouch: func(a *Auth) bool {
			if !f.vouch.Load() || a == nil {
				return false
			}
			if marked, ok := a.Metadata[ProvimuxPluginCredentialMark].(bool); ok && marked {
				return false
			}
			return true
		},
		entry: func(_ *readings.Catalog, _ *Auth, sent executor.ProvimuxSentRequest) string {
			if sent.Model == "" {
				return ""
			}
			v, _ := f.entryName.Load().(string)
			return v
		},
	})
	t.Cleanup(func() {
		provimuxAnswerEntry.Store(prevEntry)
		restoreShipped()
		SetProvimuxMarkerKey(nil)
		logging.SetProvimuxAnsweredBy(prevAnswered)
	})
	return f
}

func (f *keeperRaceFixture) registerAuth(a *Auth, models ...string) *Auth {
	f.t.Helper()
	reg := registry.GetGlobalRegistry()
	var infos []*registry.ModelInfo
	for _, m := range models {
		infos = append(infos, &registry.ModelInfo{ID: m})
	}
	reg.RegisterClient(a.ID, a.Provider, infos)
	f.t.Cleanup(func() { reg.UnregisterClient(a.ID) })
	saved, err := f.manager.Register(context.Background(), a)
	if err != nil {
		f.t.Fatalf("register auth %s: %v", a.ID, err)
	}
	return saved
}

func (f *keeperRaceFixture) recordRow(caller, model, protocol, sessionID string, a *Auth, wire *keeperpin.Wire, entry string) (*KeeperTurn, keeperpin.Quote) {
	f.t.Helper()
	id := session.KeeperIdentity{Family: "pi", Role: "root", Session: sessionID}
	turn := f.manager.ProvimuxKeeperTurn(caller, model, protocol, id, true)
	if turn == nil {
		f.t.Fatalf("ProvimuxKeeperTurn returned nil for %s/%s/%s", caller, model, protocol)
	}
	wire.ValidTerminal.Store(true)
	turn.Pending()
	turn.SetWinner(&KeeperWinner{
		AuthID:    a.ID,
		Provider:  keeperProvider(a),
		Epoch:     a.RegistrationEpoch,
		Version:   a.CredentialVersion,
		Marker:    a.ProvimuxAccountMarker(),
		Model:     wire.Model,
		Entry:     entry,
		Wire:      wire,
		Authority: turn.authority,
	})
	turn.Finish(true)
	cache := wire.Terms.Retention
	if protocol == keeperpin.Messages && !wire.Terms.Explicit && cache == "5m" {
		cache = ""
	}
	return turn, keeperpin.Quote{
		Marker: a.ProvimuxAccountMarker(),
		Entry:  entry,
		Cache:  cache,
	}
}

func claudeAPIKeyAuth(id, apiKey string) *Auth {
	return &Auth{
		ID:       id,
		Provider: "claude",
		Status:   StatusActive,
		Attributes: map[string]string{
			"auth_kind": "apikey",
			"api_key":   apiKey,
		},
	}
}

func codexOAuthAuth(id, accessToken, workspace string) *Auth {
	return &Auth{
		ID:       id,
		Provider: "codex",
		Status:   StatusActive,
		Attributes: map[string]string{
			"auth_kind": "oauth",
		},
		Metadata: map[string]any{
			"type":         "codex",
			"access_token": accessToken,
			"account_id":   workspace,
		},
	}
}

func geminiAPIKeyAuth(id, apiKey string) *Auth {
	return &Auth{
		ID:       id,
		Provider: "gemini",
		Status:   StatusActive,
		Attributes: map[string]string{
			"auth_kind": "apikey",
			"api_key":   apiKey,
		},
	}
}

func keeperWire(model, host, signer, workspace string, terms keeperpin.Terms) *keeperpin.Wire {
	return &keeperpin.Wire{
		Model:     model,
		Host:      host,
		Signer:    signer,
		Workspace: workspace,
		Terms:     terms,
	}
}

func keeperTestOptions() executor.Options {
	return executor.Options{Metadata: map[string]any{}}
}

// Account replacement before or mid-flight (epoch change, version bump,
// generation change, or token swap) must refuse with zero upstream sends.
func TestKeeperPinAccountReplacementRace(t *testing.T) {
	const model = "claude-sonnet-4-6"
	const entry = "anthropic/claude-sonnet-4-6"

	t.Run("mid_flight_mutations_refuse_and_send_nothing", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			mutate func(*testing.T, *Manager, *Auth)
		}{
			{
				name: "generation_and_version_bump",
				mutate: func(t *testing.T, m *Manager, a *Auth) {
					updated := a.Clone()
					updated.Attributes["api_key"] = "sk-ant-replaced-mid-flight"
					if _, err := m.Update(context.Background(), updated); err != nil {
						t.Errorf("update auth: %v", err)
					}
				},
			},
			{
				name: "unregister_and_reregister_new_epoch",
				mutate: func(t *testing.T, m *Manager, a *Auth) {
					m.Remove(context.Background(), a.ID)
					readded := claudeAPIKeyAuth(a.ID, a.Attributes["api_key"])
					if _, err := m.Register(context.Background(), readded); err != nil {
						t.Errorf("reregister auth: %v", err)
					}
				},
			},
			{
				name: "disable_mid_flight",
				mutate: func(t *testing.T, m *Manager, a *Auth) {
					disabled := a.Clone()
					disabled.Disabled = true
					if _, err := m.Update(context.Background(), disabled); err != nil {
						t.Errorf("disable auth: %v", err)
					}
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newKeeperRaceFixture(t)
				f.entryName.Store(entry)
				exec := &keeperTestExecutor{provider: "claude", host: "api.anthropic.com"}
				f.manager.RegisterExecutor(exec)

				saved := f.registerAuth(claudeAPIKeyAuth("claude-replace-"+tc.name, "sk-ant-original-"+tc.name), model)
				wire := keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
				turn, quote := f.recordRow("caller-1", model, keeperpin.Messages, "sess-1", saved, wire, entry)

				exec.beforeAdmit = func(_ context.Context, _ *Auth, _ *keeperpin.Attempt) {
					tc.mutate(t, f.manager, saved)
				}
				exec.wireFn = func(_ context.Context, _ *Auth, _ executor.Request, _ executor.Options) *keeperpin.Wire {
					return keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
				}

				_, err := f.manager.ExecuteKeeper(context.Background(), turn, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), quote, nil)
				if !errors.Is(err, keeperpin.ErrRefused) {
					t.Fatalf("ExecuteKeeper err = %v, want ErrRefused", err)
				}
				if sends := exec.sends.Load(); sends != 0 {
					t.Fatalf("upstream sends = %d, want 0", sends)
				}
			})
		}
	})

	t.Run("concurrent_replacement_under_race", func(t *testing.T) {
		f := newKeeperRaceFixture(t)
		f.entryName.Store(entry)
		exec := &keeperTestExecutor{provider: "claude", host: "api.anthropic.com"}
		f.manager.RegisterExecutor(exec)

		const authID = "claude-race-replace"
		saved := f.registerAuth(claudeAPIKeyAuth(authID, "sk-ant-race-v0"), model)
		wire := keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
		turn, quote := f.recordRow("caller-race", model, keeperpin.Messages, "sess-race", saved, wire, entry)

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 1; i <= 40; i++ {
				if i%2 == 0 {
					f.manager.Remove(context.Background(), authID)
					_, _ = f.manager.Register(context.Background(), claudeAPIKeyAuth(authID, fmt.Sprintf("sk-ant-race-v%d", i)))
				} else {
					_, _ = f.manager.Update(context.Background(), claudeAPIKeyAuth(authID, fmt.Sprintf("sk-ant-race-v%d", i)))
				}
			}
		}()

		var admittedCount atomic.Int64
		for g := 0; g < 6; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for i := 0; i < 25; i++ {
					res, err := f.manager.ExecuteKeeper(context.Background(), turn, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), quote, nil)
					if err == nil {
						admittedCount.Add(1)
						res.Finish()
					} else if !errors.Is(err, keeperpin.ErrRefused) {
						t.Errorf("unexpected error during replacement race: %v", err)
					}
				}
			}()
		}
		close(start)
		wg.Wait()

		if got, want := exec.sends.Load(), admittedCount.Load(); got != want {
			t.Fatalf("sends = %d, admitted successes = %d; failed proofs must never send", got, want)
		}
	})
}

// An overlapping ordinary turn (pending or finished with a new winner or
// unproved winner) must block in-flight admission with zero upstream sends.
func TestKeeperPinInFlightWinnerChangeRace(t *testing.T) {
	const model = "claude-sonnet-4-6"
	const entry = "anthropic/claude-sonnet-4-6"

	t.Run("mid_flight_pending_replacement_and_ambiguous_finish", func(t *testing.T) {
		for _, mode := range []string{"conflicting_pending", "replaced_winner", "ambiguous_winner_clears_row"} {
			t.Run(mode, func(t *testing.T) {
				f := newKeeperRaceFixture(t)
				f.entryName.Store(entry)
				exec := &keeperTestExecutor{provider: "claude", host: "api.anthropic.com"}
				f.manager.RegisterExecutor(exec)

				acct1 := f.registerAuth(claudeAPIKeyAuth("claude-win-1-"+mode, "sk-ant-win-1-"+mode), model)
				acct2 := f.registerAuth(claudeAPIKeyAuth("claude-win-2-"+mode, "sk-ant-win-2-"+mode), model)

				w1 := keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
				turn, quote := f.recordRow("caller-win", model, keeperpin.Messages, "sess-win", acct1, w1, entry)

				var pendingCleanup *KeeperTurn
				exec.beforeAdmit = func(_ context.Context, _ *Auth, _ *keeperpin.Attempt) {
					switch mode {
					case "conflicting_pending":
						other := f.manager.ProvimuxKeeperTurn("caller-win", model, keeperpin.Messages, session.KeeperIdentity{Family: "pi", Role: "root", Session: "sess-win"}, true)
						other.Pending()
						pendingCleanup = other
					case "replaced_winner":
						w2 := keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
						f.recordRow("caller-win", model, keeperpin.Messages, "sess-win", acct2, w2, entry)
					case "ambiguous_winner_clears_row":
						ambig := f.manager.ProvimuxKeeperTurn("caller-win", model, keeperpin.Messages, session.KeeperIdentity{}, false)
						ambig.Pending()
						ambig.Finish(true)
					}
				}
				t.Cleanup(func() {
					if pendingCleanup != nil {
						pendingCleanup.Finish(false)
					}
				})

				_, err := f.manager.ExecuteKeeper(context.Background(), turn, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), quote, nil)
				if !errors.Is(err, keeperpin.ErrRefused) {
					t.Fatalf("%s: ExecuteKeeper err = %v, want ErrRefused", mode, err)
				}
				if sends := exec.sends.Load(); sends != 0 {
					t.Fatalf("%s: upstream sends = %d, want 0", mode, sends)
				}
			})
		}
	})

	t.Run("concurrent_ordinary_turns_and_keeper_race", func(t *testing.T) {
		f := newKeeperRaceFixture(t)
		f.entryName.Store(entry)
		exec := &keeperTestExecutor{provider: "claude", host: "api.anthropic.com"}
		f.manager.RegisterExecutor(exec)

		acct1 := f.registerAuth(claudeAPIKeyAuth("claude-win-race-1", "sk-ant-win-race-1"), model)
		acct2 := f.registerAuth(claudeAPIKeyAuth("claude-win-race-2", "sk-ant-win-race-2"), model)

		w1 := keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
		turn1, quote1 := f.recordRow("caller-race-win", model, keeperpin.Messages, "sess-race-win", acct1, w1, entry)
		origRow := f.manager.keeperAnswers.rows[turn1.key]

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 60; i++ {
				id := session.KeeperIdentity{Family: "pi", Role: "root", Session: "sess-race-win"}
				if i%3 == 0 {
					// Unproved turn clears the row.
					u := f.manager.ProvimuxKeeperTurn("caller-race-win", model, keeperpin.Messages, id, true)
					u.Pending()
					u.Finish(true)
					continue
				}
				target := acct1
				if i%2 == 1 {
					target = acct2
				}
				tOrd := f.manager.ProvimuxKeeperTurn("caller-race-win", model, keeperpin.Messages, id, true)
				tOrd.Pending()
				w := keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
				w.ValidTerminal.Store(true)
				tOrd.SetWinner(&KeeperWinner{
					AuthID:    target.ID,
					Provider:  "claude",
					Epoch:     target.RegistrationEpoch,
					Version:   target.CredentialVersion,
					Marker:    target.ProvimuxAccountMarker(),
					Model:     model,
					Entry:     entry,
					Wire:      w,
					Authority: tOrd.authority,
				})
				tOrd.Finish(true)
			}
		}()

		var successes atomic.Int64
		for g := 0; g < 6; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for i := 0; i < 25; i++ {
					turn1.touch(origRow)
					res, err := f.manager.ExecuteKeeper(context.Background(), turn1, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), quote1, nil)
					if err == nil {
						successes.Add(1)
						res.Finish()
					} else if !errors.Is(err, keeperpin.ErrRefused) {
						t.Errorf("unexpected error during winner-change race: %v", err)
					}
				}
			}()
		}
		close(start)
		wg.Wait()

		if got, want := exec.sends.Load(), successes.Load(); got != want {
			t.Fatalf("sends = %d, successes = %d; refused proofs must send nothing", got, want)
		}
	})
}

// Marker collisions between two distinct AuthIDs, or token-only ("s.") markers
// across credential version or workspace changes, must never misroute or send.
func TestKeeperPinMarkerCollisionRace(t *testing.T) {
	t.Run("same_marker_different_auth_ids_never_cross_routes", func(t *testing.T) {
		const model = "claude-sonnet-4-6"
		const entry = "anthropic/claude-sonnet-4-6"
		f := newKeeperRaceFixture(t)
		f.entryName.Store(entry)
		exec := &keeperTestExecutor{provider: "claude", host: "api.anthropic.com"}
		f.manager.RegisterExecutor(exec)

		const sharedKey = "sk-ant-colliding-marker-secret"
		acctA := f.registerAuth(claudeAPIKeyAuth("claude-collide-a", sharedKey), model)
		acctB := f.registerAuth(claudeAPIKeyAuth("claude-collide-b", sharedKey), model)
		if !strings.HasPrefix(acctA.ProvimuxAccountMarker(), "a.") || acctA.ProvimuxAccountMarker() != acctB.ProvimuxAccountMarker() {
			t.Fatalf("expected colliding a. markers, got %q and %q", acctA.ProvimuxAccountMarker(), acctB.ProvimuxAccountMarker())
		}

		wire := keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
		turn, quote := f.recordRow("caller-col", model, keeperpin.Messages, "sess-col", acctA, wire, entry)

		// Happy path dispatches strictly to acctA, never acctB.
		res, err := f.manager.ExecuteKeeper(context.Background(), turn, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), quote, nil)
		if err != nil {
			t.Fatalf("expected initial keeper send to acctA to succeed, got %v", err)
		}
		if res.Winner == nil || res.Winner.AuthID != acctA.ID {
			t.Fatalf("winner = %+v, want AuthID %q", res.Winner, acctA.ID)
		}
		res.Finish()

		// Removing acctA while colliding-marker acctB remains active must refuse with 0 sends.
		f.manager.Remove(context.Background(), acctA.ID)
		sendsBefore := exec.sends.Load()
		_, err = f.manager.ExecuteKeeper(context.Background(), turn, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), quote, nil)
		if !errors.Is(err, keeperpin.ErrRefused) {
			t.Fatalf("ExecuteKeeper after removing acctA err = %v, want ErrRefused", err)
		}
		if exec.sends.Load() != sendsBefore {
			t.Fatalf("dispatched to colliding sibling auth: sends went from %d to %d", sendsBefore, exec.sends.Load())
		}
	})

	t.Run("secret_marker_version_and_workspace_collision_refuse", func(t *testing.T) {
		const model = "gpt-5.4"
		const entry = "openai/gpt-5.4"
		f := newKeeperRaceFixture(t)
		f.entryName.Store(entry)
		exec := &keeperTestExecutor{provider: "codex", host: "chatgpt.com"}
		f.manager.RegisterExecutor(exec)

		// A Codex login with no subject/email gets a token-only ("s.") marker.
		login := f.registerAuth(codexOAuthAuth("codex-s-marker", "tok-shared-secret", "ws-1"), model)
		marker := login.ProvimuxAccountMarker()
		if !strings.HasPrefix(marker, "s.") {
			t.Fatalf("expected token-only s. marker, got %q", marker)
		}

		// Workspace mismatch at Admit refuses even when marker and version match.
		wire := keeperWire(model, "chatgpt.com", "signer-1", "ws-1", keeperpin.Terms{})
		turn, quote := f.recordRow("caller-codex", model, keeperpin.Responses, "sess-ws", login, wire, entry)
		exec.wireFn = func(_ context.Context, _ *Auth, _ executor.Request, _ executor.Options) *keeperpin.Wire {
			return keeperWire(model, "chatgpt.com", "signer-1", "ws-2", keeperpin.Terms{})
		}
		_, err := f.manager.ExecuteKeeper(context.Background(), turn, []string{"codex"}, executor.Request{Model: model}, keeperTestOptions(), quote, nil)
		if !errors.Is(err, keeperpin.ErrRefused) || exec.sends.Load() != 0 {
			t.Fatalf("workspace mismatch: err=%v sends=%d, want ErrRefused and 0 sends", err, exec.sends.Load())
		}

		// Rotating the access token on an s.-marked credential keeps the exact
		// same s. marker (derived from AuthID) while bumping CredentialVersion:
		// keeperCredentialMatches must refuse with 0 sends.
		updated := login.Clone()
		updated.Metadata["access_token"] = "tok-rotated-other-account"
		savedUpdated, err := f.manager.Update(context.Background(), updated)
		if err != nil {
			t.Fatalf("update codex auth: %v", err)
		}
		if savedUpdated.ProvimuxAccountMarker() != marker {
			t.Fatalf("expected colliding s. marker %q after token rotation, got %q", marker, savedUpdated.ProvimuxAccountMarker())
		}
		if savedUpdated.CredentialVersion == login.CredentialVersion {
			t.Fatalf("expected CredentialVersion bump after token rotation, still %d", savedUpdated.CredentialVersion)
		}
		exec.wireFn = func(_ context.Context, _ *Auth, _ executor.Request, _ executor.Options) *keeperpin.Wire {
			return keeperWire(model, "chatgpt.com", "signer-1", "ws-1", keeperpin.Terms{})
		}
		_, err = f.manager.ExecuteKeeper(context.Background(), turn, []string{"codex"}, executor.Request{Model: model}, keeperTestOptions(), quote, nil)
		if !errors.Is(err, keeperpin.ErrRefused) || exec.sends.Load() != 0 {
			t.Fatalf("s. marker version bump: err=%v sends=%d, want ErrRefused and 0 sends", err, exec.sends.Load())
		}
	})

	t.Run("concurrent_sibling_collision_race", func(t *testing.T) {
		const model = "claude-sonnet-4-6"
		const entry = "anthropic/claude-sonnet-4-6"
		f := newKeeperRaceFixture(t)
		f.entryName.Store(entry)
		exec := &keeperTestExecutor{provider: "claude", host: "api.anthropic.com"}
		f.manager.RegisterExecutor(exec)

		const sharedKey = "sk-ant-concurrent-collide"
		acctA := f.registerAuth(claudeAPIKeyAuth("claude-cc-a", sharedKey), model)
		_ = f.registerAuth(claudeAPIKeyAuth("claude-cc-b", sharedKey), model)
		wire := keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
		turn, quote := f.recordRow("caller-cc", model, keeperpin.Messages, "sess-cc", acctA, wire, entry)

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 30; i++ {
				_, _ = f.manager.Update(context.Background(), claudeAPIKeyAuth("claude-cc-b", sharedKey))
			}
			f.manager.Remove(context.Background(), acctA.ID)
		}()

		for g := 0; g < 4; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for i := 0; i < 20; i++ {
					res, err := f.manager.ExecuteKeeper(context.Background(), turn, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), quote, nil)
					if err == nil {
						if res.Winner == nil || res.Winner.AuthID != acctA.ID {
							t.Errorf("keeper routed to wrong auth: %+v", res.Winner)
						}
						res.Finish()
					} else if !errors.Is(err, keeperpin.ErrRefused) {
						t.Errorf("unexpected error: %v", err)
					}
				}
			}()
		}
		close(start)
		wg.Wait()
	})
}

// Config turnover, any pinned provider's executor revision change (Claude,
// Codex, Gemini, compat), or TTL expiration (pre-check or mid-flight) must invalidate
// authority and refuse with zero upstream sends.
func TestKeeperPinExpiredAuthorityRace(t *testing.T) {
	const model = "claude-sonnet-4-6"
	const entry = "anthropic/claude-sonnet-4-6"

	t.Run("turnover_and_ttl_expiry_mid_flight", func(t *testing.T) {
		for _, tc := range []struct {
			name   string
			expire func(*Manager)
		}{
			{
				name: "config_turnover",
				expire: func(m *Manager) {
					m.SetConfig(&internalconfig.Config{})
				},
			},
			{
				name: "same_provider_executor_turnover",
				expire: func(m *Manager) {
					m.RegisterExecutor(&keeperTestExecutor{provider: "claude", host: "api.anthropic.com"})
				},
			},
			{
				name: "other_pinned_provider_codex_executor_turnover",
				expire: func(m *Manager) {
					m.RegisterExecutor(&keeperTestExecutor{provider: "codex", host: "api.openai.com"})
				},
			},
			{
				name: "other_pinned_provider_gemini_executor_turnover",
				expire: func(m *Manager) {
					m.RegisterExecutor(&keeperTestExecutor{provider: "gemini", host: "generativelanguage.googleapis.com"})
				},
			},
			{
				name: "compat_executor_turnover",
				expire: func(m *Manager) {
					m.RegisterExecutor(&keeperTestExecutor{provider: "openai-compatible-my-kimi"})
				},
			},
			{
				name: "compat_executor_removal",
				expire: func(m *Manager) {
					m.UnregisterExecutor("openai-compatible-my-kimi")
				},
			},
			{
				name: "ttl_expired_mid_flight",
				expire: func(m *Manager) {
					ProvimuxKeeperAgeForTest(m, 2*time.Hour)
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newKeeperRaceFixture(t)
				f.entryName.Store(entry)
				exec := &keeperTestExecutor{provider: "claude", host: "api.anthropic.com"}
				f.manager.RegisterExecutor(exec)

				saved := f.registerAuth(claudeAPIKeyAuth("claude-auth-exp-"+tc.name, "sk-ant-exp-"+tc.name), model)
				wire := keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
				turn, quote := f.recordRow("caller-exp", model, keeperpin.Messages, "sess-exp", saved, wire, entry)

				exec.beforeAdmit = func(_ context.Context, _ *Auth, _ *keeperpin.Attempt) {
					tc.expire(f.manager)
				}

				_, err := f.manager.ExecuteKeeper(context.Background(), turn, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), quote, nil)
				if !errors.Is(err, keeperpin.ErrRefused) {
					t.Fatalf("%s: err = %v, want ErrRefused", tc.name, err)
				}
				if sends := exec.sends.Load(); sends != 0 {
					t.Fatalf("%s: sends = %d, want 0", tc.name, sends)
				}
			})
		}
	})

	t.Run("concurrent_authority_turnover_race", func(t *testing.T) {
		f := newKeeperRaceFixture(t)
		f.entryName.Store(entry)
		exec := &keeperTestExecutor{provider: "claude", host: "api.anthropic.com"}
		f.manager.RegisterExecutor(exec)

		saved := f.registerAuth(claudeAPIKeyAuth("claude-auth-race", "sk-ant-auth-race"), model)
		wire := keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
		turn, quote := f.recordRow("caller-auth-race", model, keeperpin.Messages, "sess-auth-race", saved, wire, entry)

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 30; i++ {
				switch i % 3 {
				case 0:
					f.manager.SetConfig(&internalconfig.Config{})
				case 1:
					f.manager.RegisterExecutor(&keeperTestExecutor{provider: "codex", host: "api.openai.com"})
				case 2:
					ProvimuxKeeperAgeForTest(f.manager, time.Minute)
				}
			}
		}()

		var successes atomic.Int64
		for g := 0; g < 6; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for i := 0; i < 20; i++ {
					stale := f.manager.ProvimuxKeeperTurn("caller-auth-race", model, keeperpin.Messages, session.KeeperIdentity{Family: "pi", Role: "root", Session: "sess-auth-race"}, true)
					stale.Pending()
					stale.Finish(false)
					res, err := f.manager.ExecuteKeeper(context.Background(), turn, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), quote, nil)
					if err == nil {
						successes.Add(1)
						res.Finish()
					} else if !errors.Is(err, keeperpin.ErrRefused) {
						t.Errorf("unexpected error during authority race: %v", err)
					}
				}
			}()
		}
		close(start)
		wg.Wait()

		if got, want := exec.sends.Load(), successes.Load(); got != want {
			t.Fatalf("sends = %d, successes = %d", got, want)
		}
	})
}

// ExecuteKeeper never retries or fails over to another credential, admits at
// most one wire send per execution, and preserves post-admission errors.
func TestKeeperPinNoRetriesAndRetrySafetyRace(t *testing.T) {
	const model = "claude-sonnet-4-6"
	const entry = "anthropic/claude-sonnet-4-6"

	t.Run("upstream_retryable_error_never_retries_or_fails_over", func(t *testing.T) {
		f := newKeeperRaceFixture(t)
		f.entryName.Store(entry)
		exec := &keeperTestExecutor{provider: "claude", host: "api.anthropic.com"}
		f.manager.RegisterExecutor(exec)

		acct1 := f.registerAuth(claudeAPIKeyAuth("claude-retry-1", "sk-ant-retry-1"), model)
		_ = f.registerAuth(claudeAPIKeyAuth("claude-retry-2", "sk-ant-retry-2"), model)

		wire := keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
		turn, quote := f.recordRow("caller-retry", model, keeperpin.Messages, "sess-retry", acct1, wire, entry)

		upstreamErr := &Error{Code: "overloaded", Message: "upstream busy", HTTPStatus: http.StatusServiceUnavailable}
		exec.afterAdmit = func(_ context.Context, _ *Auth, _ *keeperpin.Attempt, _ bool) (executor.Response, error) {
			exec.sends.Add(1)
			return executor.Response{}, upstreamErr
		}

		_, err := f.manager.ExecuteKeeper(context.Background(), turn, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), quote, nil)
		if !errors.Is(err, upstreamErr) {
			t.Fatalf("err = %v, want %v", err, upstreamErr)
		}
		if exec.execCalls.Load() != 1 || exec.sends.Load() != 1 {
			t.Fatalf("execCalls=%d sends=%d, want exactly 1 (no retries or failover)", exec.execCalls.Load(), exec.sends.Load())
		}
		if got, _ := exec.lastAuthID.Load().(string); got != acct1.ID {
			t.Fatalf("lastAuthID = %q, want %q", got, acct1.ID)
		}
	})

	t.Run("second_admit_within_same_execution_is_denied", func(t *testing.T) {
		f := newKeeperRaceFixture(t)
		f.entryName.Store(entry)
		exec := &keeperTestExecutor{provider: "claude", host: "api.anthropic.com"}
		f.manager.RegisterExecutor(exec)

		acct := f.registerAuth(claudeAPIKeyAuth("claude-single-admit", "sk-ant-single-admit"), model)
		wire := keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
		turn, quote := f.recordRow("caller-single", model, keeperpin.Messages, "sess-single", acct, wire, entry)

		var secondAdmitted atomic.Bool
		exec.afterAdmit = func(_ context.Context, _ *Auth, attempt *keeperpin.Attempt, _ bool) (executor.Response, error) {
			exec.sends.Add(1)
			secondAdmitted.Store(attempt.Admit(keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})))
			return executor.Response{Payload: []byte(`{"id":"msg_ok"}`)}, nil
		}

		res, err := f.manager.ExecuteKeeper(context.Background(), turn, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), quote, nil)
		if err != nil {
			t.Fatalf("ExecuteKeeper err = %v, want nil", err)
		}
		res.Finish()
		if secondAdmitted.Load() {
			t.Fatal("second Admit within one ExecuteKeeper call succeeded; must admit at most once")
		}
		if exec.sends.Load() != 1 {
			t.Fatalf("sends = %d, want 1", exec.sends.Load())
		}
	})

	t.Run("post_admit_err_refused_becomes_upstream_error_not_pre_send_refusal", func(t *testing.T) {
		f := newKeeperRaceFixture(t)
		f.entryName.Store(entry)
		exec := &keeperTestExecutor{provider: "claude", host: "api.anthropic.com"}
		f.manager.RegisterExecutor(exec)

		acct := f.registerAuth(claudeAPIKeyAuth("claude-post-refused", "sk-ant-post-refused"), model)
		wire := keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
		turn, quote := f.recordRow("caller-post", model, keeperpin.Messages, "sess-post", acct, wire, entry)

		exec.afterAdmit = func(_ context.Context, _ *Auth, _ *keeperpin.Attempt, _ bool) (executor.Response, error) {
			exec.sends.Add(1)
			return executor.Response{}, keeperpin.ErrRefused
		}

		_, err := f.manager.ExecuteKeeper(context.Background(), turn, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), quote, nil)
		if err == nil || errors.Is(err, keeperpin.ErrRefused) {
			t.Fatalf("err = %v, want non-ErrRefused upstream error after admission", err)
		}
		var authErr *Error
		if !errors.As(err, &authErr) || authErr.Code != "invalid_upstream_response" {
			t.Fatalf("err = %v, want invalid_upstream_response", err)
		}
	})

	t.Run("concurrent_repeated_keeper_requests_race", func(t *testing.T) {
		f := newKeeperRaceFixture(t)
		f.entryName.Store(entry)
		exec := &keeperTestExecutor{provider: "claude", host: "api.anthropic.com"}
		f.manager.RegisterExecutor(exec)

		acct := f.registerAuth(claudeAPIKeyAuth("claude-repeat-race", "sk-ant-repeat-race"), model)
		wire := keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
		turn, quote := f.recordRow("caller-repeat", model, keeperpin.Messages, "sess-repeat", acct, wire, entry)

		// Sequential repeated keeper refreshes on the same live row all succeed.
		for i := 0; i < 3; i++ {
			res, err := f.manager.ExecuteKeeper(context.Background(), turn, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), quote, nil)
			if err != nil {
				t.Fatalf("sequential refresh %d failed: %v", i, err)
			}
			res.Finish()
		}
		if exec.sends.Load() != 3 {
			t.Fatalf("sequential sends = %d, want 3", exec.sends.Load())
		}

		// Under concurrent keeper calls, MarkResult advances auth.Generation; any
		// call whose prepared generation was superseded before Admit must refuse
		// with ErrRefused and send nothing, while admitted calls send exactly once.
		var successes atomic.Int64
		successes.Store(3)
		var wg sync.WaitGroup
		for g := 0; g < 8; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for i := 0; i < 15; i++ {
					res, err := f.manager.ExecuteKeeper(context.Background(), turn, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), quote, nil)
					if err == nil {
						successes.Add(1)
						res.Finish()
					} else if !errors.Is(err, keeperpin.ErrRefused) {
						t.Errorf("unexpected error during concurrent keeper calls: %v", err)
						return
					}
				}
			}()
		}
		wg.Wait()
		if got, want := exec.sends.Load(), successes.Load(); got != want {
			t.Fatalf("sends = %d, successes = %d; refused concurrent calls must send nothing", got, want)
		}
	})
}

// Revoking capability (answered-by off, foreign executor, plugin vouch failure,
// credential attribute disqualification, Home mode, model unregistration, or
// observed billing flip) must refuse with zero upstream sends.
func TestKeeperPinRevokedCapabilityRace(t *testing.T) {
	t.Run("revocations_refuse_and_send_nothing", func(t *testing.T) {
		for _, tc := range []struct {
			name      string
			protocol  string
			provider  string
			host      string
			model     string
			entry     string
			makeAuth  func(string) *Auth
			terms     keeperpin.Terms
			setup     func(*keeperRaceFixture, *Auth)
			revoke    func(*testing.T, *keeperRaceFixture, *Auth)
			wantSupp  bool // expected AuthSupportsKeeperPin after revoke
			checkSupp bool
		}{
			{
				name:     "answered_by_disabled",
				protocol: keeperpin.Messages,
				provider: "claude",
				host:     "api.anthropic.com",
				model:    "claude-sonnet-4-6",
				entry:    "anthropic/claude-sonnet-4-6",
				makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-cap-1") },
				terms:    keeperpin.Terms{Retention: "5m"},
				revoke: func(_ *testing.T, _ *keeperRaceFixture, _ *Auth) {
					logging.SetProvimuxAnsweredBy(false)
				},
				checkSupp: true,
				wantSupp:  false,
			},
			{
				name:     "plugin_vouch_revoked",
				protocol: keeperpin.Messages,
				provider: "claude",
				host:     "api.anthropic.com",
				model:    "claude-sonnet-4-6",
				entry:    "anthropic/claude-sonnet-4-6",
				makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-cap-2") },
				terms:    keeperpin.Terms{Retention: "5m"},
				revoke: func(_ *testing.T, f *keeperRaceFixture, _ *Auth) {
					f.vouch.Store(false)
				},
				checkSupp: true,
				wantSupp:  false,
			},
			{
				name:     "foreign_executor_registered_then_restored",
				protocol: keeperpin.Messages,
				provider: "claude",
				host:     "api.anthropic.com",
				model:    "claude-sonnet-4-6",
				entry:    "anthropic/claude-sonnet-4-6",
				makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-cap-3") },
				terms:    keeperpin.Terms{Retention: "5m"},
				revoke: func(_ *testing.T, f *keeperRaceFixture, _ *Auth) {
					f.manager.RegisterExecutor(&keeperTestExecutor{provider: "claude", foreign: true, host: "api.anthropic.com"})
					f.manager.RegisterExecutor(&keeperTestExecutor{provider: "claude", foreign: false, host: "api.anthropic.com"})
				},
			},
			{
				name:     "gemini_header_attribute_added_mid_flight",
				protocol: keeperpin.Responses,
				provider: "gemini",
				host:     "generativelanguage.googleapis.com",
				model:    "gemini-2.5-pro",
				entry:    "google/gemini-2.5-pro",
				makeAuth: func(id string) *Auth { return geminiAPIKeyAuth(id, "AIza-cap-gemini") },
				terms:    keeperpin.Terms{},
				revoke: func(t *testing.T, f *keeperRaceFixture, a *Auth) {
					updated := a.Clone()
					updated.Attributes["header:X-Custom"] = "1"
					if _, err := f.manager.Update(context.Background(), updated); err != nil {
						t.Errorf("update gemini auth: %v", err)
					}
					if f.manager.AuthSupportsKeeperPin(updated, keeperpin.Responses) {
						t.Error("gemini auth with custom header still advertised keeper pin support")
					}
				},
			},
			{
				name:     "codex_websockets_enabled_mid_flight",
				protocol: keeperpin.Responses,
				provider: "codex",
				host:     "chatgpt.com",
				model:    "gpt-5.4",
				entry:    "openai/gpt-5.4",
				makeAuth: func(id string) *Auth { return codexOAuthAuth(id, "tok-cap-codex", "ws-cap") },
				terms:    keeperpin.Terms{},
				revoke: func(t *testing.T, f *keeperRaceFixture, a *Auth) {
					updated := a.Clone()
					updated.Attributes["websockets"] = "true"
					if _, err := f.manager.Update(context.Background(), updated); err != nil {
						t.Errorf("update codex auth: %v", err)
					}
					if f.manager.AuthSupportsKeeperPin(updated, keeperpin.Responses) {
						t.Error("codex auth with websockets still advertised keeper pin support")
					}
				},
			},
			{
				name:     "model_unregistered_mid_flight",
				protocol: keeperpin.Messages,
				provider: "claude",
				host:     "api.anthropic.com",
				model:    "claude-sonnet-4-6",
				entry:    "anthropic/claude-sonnet-4-6",
				makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-cap-unreg") },
				terms:    keeperpin.Terms{Retention: "5m"},
				revoke: func(_ *testing.T, _ *keeperRaceFixture, a *Auth) {
					registry.GetGlobalRegistry().UnregisterClient(a.ID)
				},
			},
			{
				name:     "home_mode_enabled_mid_flight",
				protocol: keeperpin.Messages,
				provider: "claude",
				host:     "api.anthropic.com",
				model:    "claude-sonnet-4-6",
				entry:    "anthropic/claude-sonnet-4-6",
				makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-cap-home") },
				terms:    keeperpin.Terms{Retention: "5m"},
				revoke: func(_ *testing.T, f *keeperRaceFixture, _ *Auth) {
					f.manager.SetConfig(&internalconfig.Config{Home: internalconfig.HomeConfig{Enabled: true}})
				},
			},
			{
				name:     "billing_mode_flipped_mid_flight",
				protocol: keeperpin.Messages,
				provider: "claude",
				host:     "api.anthropic.com",
				model:    "claude-sonnet-4-6",
				entry:    "anthropic/claude-sonnet-4-6",
				makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-cap-bill") },
				terms:    keeperpin.Terms{Retention: "5m"},
				setup: func(f *keeperRaceFixture, a *Auth) {
					f.manager.recordProvimuxBillingMode(provimuxBillingGeneration(a), "claude-sonnet-4-6", "included")
				},
				revoke: func(_ *testing.T, f *keeperRaceFixture, a *Auth) {
					f.manager.recordProvimuxBillingMode(provimuxBillingGeneration(a), "claude-sonnet-4-6", "usage_credits")
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				f := newKeeperRaceFixture(t)
				f.entryName.Store(tc.entry)
				exec := &keeperTestExecutor{provider: tc.provider, host: tc.host}
				f.manager.RegisterExecutor(exec)

				saved := f.registerAuth(tc.makeAuth("cap-"+tc.name), tc.model)
				if !f.manager.AuthSupportsKeeperPin(saved, tc.protocol) {
					t.Fatalf("expected AuthSupportsKeeperPin=true before revoke")
				}
				if tc.setup != nil {
					tc.setup(f, saved)
				}
				ws := ""
				if saved.Metadata != nil {
					ws, _ = saved.Metadata["account_id"].(string)
				}
				wire := keeperWire(tc.model, tc.host, "signer-1", ws, tc.terms)
				turn, quote := f.recordRow("caller-cap", tc.model, tc.protocol, "sess-cap", saved, wire, tc.entry)

				exec.wireFn = func(_ context.Context, _ *Auth, _ executor.Request, _ executor.Options) *keeperpin.Wire {
					return keeperWire(tc.model, tc.host, "signer-1", ws, tc.terms)
				}
				exec.beforeAdmit = func(_ context.Context, _ *Auth, _ *keeperpin.Attempt) {
					tc.revoke(t, f, saved)
				}

				_, err := f.manager.ExecuteKeeper(context.Background(), turn, []string{tc.provider}, executor.Request{Model: tc.model}, keeperTestOptions(), quote, nil)
				if !errors.Is(err, keeperpin.ErrRefused) {
					t.Fatalf("%s: err = %v, want ErrRefused", tc.name, err)
				}
				if sends := exec.sends.Load(); sends != 0 {
					t.Fatalf("%s: sends = %d, want 0", tc.name, sends)
				}
				if tc.checkSupp && f.manager.AuthSupportsKeeperPin(saved, tc.protocol) != tc.wantSupp {
					t.Fatalf("%s: AuthSupportsKeeperPin = %v, want %v", tc.name, !tc.wantSupp, tc.wantSupp)
				}
			})
		}
	})

	t.Run("foreign_executor_permanently_blocks_post_restore_fresh_row", func(t *testing.T) {
		const model = "claude-sonnet-4-6"
		const entry = "anthropic/claude-sonnet-4-6"
		terms := keeperpin.Terms{Retention: "5m"}

		// Control: native-only manager with identical setup succeeds.
		ctrl := newKeeperRaceFixture(t)
		ctrl.entryName.Store(entry)
		ctrlExec := &keeperTestExecutor{provider: "claude", host: "api.anthropic.com"}
		ctrl.manager.RegisterExecutor(ctrlExec)
		ctrlAuth := ctrl.registerAuth(claudeAPIKeyAuth("cap-foreign-ctrl", "sk-ant-cap-foreign"), model)
		ctrlTurn, ctrlQuote := ctrl.recordRow("caller-foreign", model, keeperpin.Messages, "sess-foreign", ctrlAuth, keeperWire(model, "api.anthropic.com", "signer-1", "", terms), entry)
		ctrlRes, err := ctrl.manager.ExecuteKeeper(context.Background(), ctrlTurn, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), ctrlQuote, nil)
		if err != nil {
			t.Fatalf("control ExecuteKeeper failed: %v", err)
		}
		ctrlRes.Finish()
		if ctrlExec.sends.Load() != 1 {
			t.Fatalf("control sends = %d, want 1", ctrlExec.sends.Load())
		}

		// Register native -> foreign -> restore native, then record a FRESH row
		// under the post-restore authority so keeperCandidate's authority check
		// passes and provimuxForeignTookPart is what blocks admission.
		f := newKeeperRaceFixture(t)
		f.entryName.Store(entry)
		f.manager.RegisterExecutor(&keeperTestExecutor{provider: "claude", host: "api.anthropic.com"})
		f.manager.RegisterExecutor(&keeperTestExecutor{provider: "claude", foreign: true, host: "api.anthropic.com"})
		restored := &keeperTestExecutor{provider: "claude", foreign: false, host: "api.anthropic.com"}
		f.manager.RegisterExecutor(restored)

		saved := f.registerAuth(claudeAPIKeyAuth("cap-foreign-post-restore", "sk-ant-cap-foreign"), model)
		freshTurn, freshQuote := f.recordRow("caller-foreign", model, keeperpin.Messages, "sess-foreign", saved, keeperWire(model, "api.anthropic.com", "signer-1", "", terms), entry)

		f.manager.mu.RLock()
		currentAuthority := f.manager.keeperAuthorityLocked()
		f.manager.mu.RUnlock()
		if currentAuthority != freshTurn.authority {
			t.Fatalf("freshTurn authority %+v != current authority %+v", freshTurn.authority, currentAuthority)
		}
		if !f.manager.provimuxForeignTookPart(saved, restored) {
			t.Fatal("expected provimuxForeignTookPart=true after foreign executor registration")
		}

		_, err = f.manager.ExecuteKeeper(context.Background(), freshTurn, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), freshQuote, nil)
		if !errors.Is(err, keeperpin.ErrRefused) {
			t.Fatalf("post-restore fresh row err = %v, want ErrRefused", err)
		}
		if restored.execCalls.Load() != 0 || restored.sends.Load() != 0 {
			t.Fatalf("restored executor called despite foreign mark: execCalls=%d sends=%d, want 0/0", restored.execCalls.Load(), restored.sends.Load())
		}
	})

	t.Run("concurrent_vouch_and_billing_revocation_race", func(t *testing.T) {
		const model = "claude-sonnet-4-6"
		const entry = "anthropic/claude-sonnet-4-6"
		f := newKeeperRaceFixture(t)
		f.entryName.Store(entry)
		exec := &keeperTestExecutor{provider: "claude", host: "api.anthropic.com"}
		f.manager.RegisterExecutor(exec)

		saved := f.registerAuth(claudeAPIKeyAuth("claude-cap-race", "sk-ant-cap-race"), model)
		f.manager.recordProvimuxBillingMode(provimuxBillingGeneration(saved), model, "included")
		wire := keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
		turn, quote := f.recordRow("caller-cap-race", model, keeperpin.Messages, "sess-cap-race", saved, wire, entry)

		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			for i := 0; i < 40; i++ {
				f.vouch.Store(i%2 == 0)
				if i == 20 {
					f.manager.recordProvimuxBillingMode(provimuxBillingGeneration(saved), model, "usage_credits")
				}
			}
		}()

		var successes atomic.Int64
		for g := 0; g < 6; g++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				for i := 0; i < 20; i++ {
					_ = f.manager.AuthSupportsKeeperPin(saved, keeperpin.Messages)
					res, err := f.manager.ExecuteKeeper(context.Background(), turn, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), quote, nil)
					if err == nil {
						successes.Add(1)
						res.Finish()
					} else if !errors.Is(err, keeperpin.ErrRefused) {
						t.Errorf("unexpected error during capability race: %v", err)
					}
				}
			}()
		}
		close(start)
		wg.Wait()

		if got, want := exec.sends.Load(), successes.Load(); got != want {
			t.Fatalf("sends = %d, successes = %d", got, want)
		}
	})
}

// Attribution requires exact same-model agreement across the recorded row,
// transport-boundary wire proof, observed HTTP request model, and result winner.
func TestKeeperPinExactSameModelAttributionRace(t *testing.T) {
	const modelA = "claude-sonnet-4-6"
	const modelB = "claude-opus-4-6"
	const entry = "anthropic/exact-model"

	t.Run("exact_model_attributed_and_mismatch_withheld_or_refused", func(t *testing.T) {
		f := newKeeperRaceFixture(t)
		f.entryName.Store(entry)
		exec := &keeperTestExecutor{provider: "claude", host: "api.anthropic.com"}
		f.manager.RegisterExecutor(exec)

		acct := f.registerAuth(claudeAPIKeyAuth("claude-exact-model", "sk-ant-exact-model"), modelA, modelB)
		wA := keeperWire(modelA, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
		turnA, quoteA := f.recordRow("caller-exact", modelA, keeperpin.Messages, "sess-exact", acct, wA, entry)

		// Exact match attributes Statement + Winner to modelA.
		res, err := f.manager.ExecuteKeeper(context.Background(), turnA, []string{"claude"}, executor.Request{Model: modelA}, keeperTestOptions(), quoteA, nil)
		if err != nil {
			t.Fatalf("exact same-model ExecuteKeeper err = %v", err)
		}
		if res.Statement.Provimux.ModelSent != modelA || res.Statement.Provimux.Entry != entry || res.Statement.Provimux.Account != quoteA.Marker {
			t.Fatalf("unexpected statement: %+v", res.Statement.Provimux)
		}
		if res.Winner == nil || res.Winner.Model != modelA || res.Winner.Marker != quoteA.Marker || res.Winner.Entry != entry {
			t.Fatalf("unexpected winner: %+v", res.Winner)
		}
		res.Finish()

		// A turn for modelB on the same session cannot reuse modelA's row.
		turnB := f.manager.ProvimuxKeeperTurn("caller-exact", modelB, keeperpin.Messages, session.KeeperIdentity{Family: "pi", Role: "root", Session: "sess-exact"}, true)
		sendsBefore := exec.sends.Load()
		_, err = f.manager.ExecuteKeeper(context.Background(), turnB, []string{"claude"}, executor.Request{Model: modelB}, keeperTestOptions(), quoteA, nil)
		if !errors.Is(err, keeperpin.ErrRefused) || exec.sends.Load() != sendsBefore {
			t.Fatalf("cross-model turn: err=%v sends=%d->%d, want ErrRefused and no send", err, sendsBefore, exec.sends.Load())
		}

		// Wire claiming modelB at Admit for modelA's row refuses before sending.
		exec.wireFn = func(_ context.Context, _ *Auth, _ executor.Request, _ executor.Options) *keeperpin.Wire {
			return keeperWire(modelB, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
		}
		_, err = f.manager.ExecuteKeeper(context.Background(), turnA, []string{"claude"}, executor.Request{Model: modelA}, keeperTestOptions(), quoteA, nil)
		if !errors.Is(err, keeperpin.ErrRefused) || exec.sends.Load() != sendsBefore {
			t.Fatalf("wire model mismatch: err=%v sends=%d->%d, want ErrRefused and no send", err, sendsBefore, exec.sends.Load())
		}

		// If the observed HTTP payload sent a different model than wire.Model,
		// keeperWinner must return nil (never falsely attribute).
		exec.wireFn = nil
		exec.sentModel = func(_ executor.Request, _ *keeperpin.Wire) string { return modelB }
		res, err = f.manager.ExecuteKeeper(context.Background(), turnA, []string{"claude"}, executor.Request{Model: modelA}, keeperTestOptions(), quoteA, nil)
		if err != nil {
			t.Fatalf("ExecuteKeeper with mismatched observed body err = %v", err)
		}
		if res.Statement.Provimux.ModelSent != modelB {
			t.Fatalf("Statement.ModelSent = %q, want %q", res.Statement.Provimux.ModelSent, modelB)
		}
		if res.Winner != nil {
			t.Fatalf("Winner = %+v, want nil when observed sent model != proved wire model", res.Winner)
		}

		// Direct observation + keeperWinner exact-model checks.
		baseCtx := context.Background()
		if f.manager.withKeeperObservation(baseCtx) != baseCtx {
			t.Fatal("withKeeperObservation modified non-observing context")
		}
		obsCtx := f.manager.withKeeperObservation(keeperpin.WithObservation(baseCtx))
		if keeperpin.CurrentAttempt(obsCtx) == nil {
			t.Fatal("withKeeperObservation did not attach Attempt")
		}
		keeperpin.CurrentAttempt(obsCtx).Wire = keeperWire(modelA, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
		var stmt logging.AuthStatement
		stmt.Provimux.Account = quoteA.Marker
		stmt.Provimux.Entry = entry
		stmt.Provimux.ModelSent = modelA
		if w := keeperWinner(obsCtx, acct, stmt); w == nil || w.Model != modelA || w.AuthID != acct.ID {
			t.Fatalf("keeperWinner exact match = %+v, want model %q", w, modelA)
		}
		stmtMismatch := stmt
		stmtMismatch.Provimux.ModelSent = modelB
		if w := keeperWinner(obsCtx, acct, stmtMismatch); w != nil {
			t.Fatalf("keeperWinner model mismatch = %+v, want nil", w)
		}
		if w := keeperWinner(baseCtx, acct, stmt); w != nil {
			t.Fatalf("keeperWinner without observation authority = %+v, want nil", w)
		}
	})

	t.Run("concurrent_two_models_same_session_race", func(t *testing.T) {
		f := newKeeperRaceFixture(t)
		f.entryName.Store(entry)
		exec := &keeperTestExecutor{provider: "claude", host: "api.anthropic.com"}
		f.manager.RegisterExecutor(exec)

		acct := f.registerAuth(claudeAPIKeyAuth("claude-two-model-race", "sk-ant-two-model-race"), modelA, modelB)
		turnA, quoteA := f.recordRow("caller-two", modelA, keeperpin.Messages, "sess-two", acct, keeperWire(modelA, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"}), entry)
		turnB, quoteB := f.recordRow("caller-two", modelB, keeperpin.Messages, "sess-two", acct, keeperWire(modelB, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"}), entry)

		var successes atomic.Int64
		var wg sync.WaitGroup
		for _, pair := range []struct {
			model string
			turn  *KeeperTurn
			quote keeperpin.Quote
		}{
			{modelA, turnA, quoteA},
			{modelB, turnB, quoteB},
		} {
			for g := 0; g < 4; g++ {
				wg.Add(1)
				go func(m string, tr *KeeperTurn, q keeperpin.Quote) {
					defer wg.Done()
					for i := 0; i < 15; i++ {
						res, err := f.manager.ExecuteKeeper(context.Background(), tr, []string{"claude"}, executor.Request{Model: m}, keeperTestOptions(), q, nil)
						if errors.Is(err, keeperpin.ErrRefused) {
							continue
						}
						if err != nil {
							t.Errorf("model %s: err=%v", m, err)
							return
						}
						successes.Add(1)
						if res.Winner == nil || res.Winner.Model != m || res.Statement.Provimux.ModelSent != m {
							t.Errorf("model %s: misattributed winner=%+v sent=%q", m, res.Winner, res.Statement.Provimux.ModelSent)
						}
						res.Finish()
					}
				}(pair.model, pair.turn, pair.quote)
			}
		}
		wg.Wait()
		if successes.Load() == 0 {
			t.Fatal("expected at least one admitted send across concurrent two-model race")
		}
		if got, want := exec.sends.Load(), successes.Load(); got != want {
			t.Fatalf("sends = %d, successes = %d; failed proofs must never send", got, want)
		}
	})
}

// Comprehensive matrix proving every failed proof refuses with ErrRefused and
// performs zero upstream sends.
func TestKeeperPinFailedProofsSendNothing(t *testing.T) {
	const model = "claude-sonnet-4-6"
	const entry = "anthropic/claude-sonnet-4-6"

	type proofCase struct {
		name     string
		protocol string
		provider string
		host     string
		makeAuth func(string) *Auth
		terms    keeperpin.Terms
		run      func(*testing.T, *keeperRaceFixture, *keeperTestExecutor, *Auth, *KeeperTurn, keeperpin.Quote) error
	}

	cases := []proofCase{
		{
			name:     "nil_turn",
			protocol: keeperpin.Messages,
			provider: "claude",
			host:     "api.anthropic.com",
			makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-fp-1") },
			terms:    keeperpin.Terms{Retention: "5m"},
			run: func(_ *testing.T, f *keeperRaceFixture, _ *keeperTestExecutor, _ *Auth, _ *KeeperTurn, q keeperpin.Quote) error {
				_, err := f.manager.ExecuteKeeper(context.Background(), nil, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), q, nil)
				return err
			},
		},
		{
			name:     "empty_session_identity",
			protocol: keeperpin.Messages,
			provider: "claude",
			host:     "api.anthropic.com",
			makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-fp-2") },
			terms:    keeperpin.Terms{Retention: "5m"},
			run: func(_ *testing.T, f *keeperRaceFixture, _ *keeperTestExecutor, _ *Auth, _ *KeeperTurn, q keeperpin.Quote) error {
				empty := f.manager.ProvimuxKeeperTurn("caller-fp", model, keeperpin.Messages, session.KeeperIdentity{}, false)
				_, err := f.manager.ExecuteKeeper(context.Background(), empty, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), q, nil)
				return err
			},
		},
		{
			name:     "unproved_ordinary_turn_no_valid_terminal",
			protocol: keeperpin.Messages,
			provider: "claude",
			host:     "api.anthropic.com",
			makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-fp-3") },
			terms:    keeperpin.Terms{Retention: "5m"},
			run: func(_ *testing.T, f *keeperRaceFixture, _ *keeperTestExecutor, a *Auth, _ *KeeperTurn, q keeperpin.Quote) error {
				id := session.KeeperIdentity{Family: "pi", Role: "root", Session: "sess-unproved"}
				tr := f.manager.ProvimuxKeeperTurn("caller-fp", model, keeperpin.Messages, id, true)
				w := keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
				// ValidTerminal deliberately left false.
				tr.Pending()
				tr.SetWinner(&KeeperWinner{
					AuthID: a.ID, Provider: "claude", Epoch: a.RegistrationEpoch, Version: a.CredentialVersion,
					Marker: a.ProvimuxAccountMarker(), Model: model, Entry: entry, Wire: w, Authority: tr.authority,
				})
				tr.Finish(true)
				_, err := f.manager.ExecuteKeeper(context.Background(), tr, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), q, nil)
				return err
			},
		},
		{
			name:     "quote_marker_mismatch",
			protocol: keeperpin.Messages,
			provider: "claude",
			host:     "api.anthropic.com",
			makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-fp-4") },
			terms:    keeperpin.Terms{Retention: "5m"},
			run: func(_ *testing.T, f *keeperRaceFixture, _ *keeperTestExecutor, _ *Auth, tr *KeeperTurn, q keeperpin.Quote) error {
				q.Marker = "a.aaaaaaaaaaaaaaaaaaaa"
				_, err := f.manager.ExecuteKeeper(context.Background(), tr, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), q, nil)
				return err
			},
		},
		{
			name:     "quote_entry_mismatch_at_admit",
			protocol: keeperpin.Messages,
			provider: "claude",
			host:     "api.anthropic.com",
			makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-fp-5") },
			terms:    keeperpin.Terms{Retention: "5m"},
			run: func(_ *testing.T, f *keeperRaceFixture, exec *keeperTestExecutor, _ *Auth, tr *KeeperTurn, q keeperpin.Quote) error {
				exec.beforeAdmit = func(_ context.Context, _ *Auth, _ *keeperpin.Attempt) {
					f.entryName.Store("anthropic/other-entry")
				}
				_, err := f.manager.ExecuteKeeper(context.Background(), tr, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), q, nil)
				return err
			},
		},
		{
			name:     "explicit_vs_default_retention_mismatch",
			protocol: keeperpin.Messages,
			provider: "claude",
			host:     "api.anthropic.com",
			makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-fp-6") },
			terms:    keeperpin.Terms{Retention: "5m", Explicit: false},
			run: func(_ *testing.T, f *keeperRaceFixture, exec *keeperTestExecutor, _ *Auth, tr *KeeperTurn, q keeperpin.Quote) error {
				exec.wireFn = func(_ context.Context, _ *Auth, _ executor.Request, _ executor.Options) *keeperpin.Wire {
					return keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m", Explicit: true})
				}
				_, err := f.manager.ExecuteKeeper(context.Background(), tr, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), q, nil)
				return err
			},
		},
		{
			name:     "tier_or_scope_or_key_mismatch_at_admit",
			protocol: keeperpin.Messages,
			provider: "claude",
			host:     "api.anthropic.com",
			makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-fp-7") },
			terms:    keeperpin.Terms{Retention: "5m", Tier: "standard", Scope: "org", Key: "k1"},
			run: func(_ *testing.T, f *keeperRaceFixture, exec *keeperTestExecutor, _ *Auth, tr *KeeperTurn, q keeperpin.Quote) error {
				exec.wireFn = func(_ context.Context, _ *Auth, _ executor.Request, _ executor.Options) *keeperpin.Wire {
					return keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m", Tier: "priority", Scope: "org", Key: "k1"})
				}
				_, err := f.manager.ExecuteKeeper(context.Background(), tr, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), q, nil)
				return err
			},
		},
		{
			name:     "provider_missing_from_route",
			protocol: keeperpin.Messages,
			provider: "claude",
			host:     "api.anthropic.com",
			makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-fp-8") },
			terms:    keeperpin.Terms{Retention: "5m"},
			run: func(_ *testing.T, f *keeperRaceFixture, _ *keeperTestExecutor, _ *Auth, tr *KeeperTurn, q keeperpin.Quote) error {
				_, err := f.manager.ExecuteKeeper(context.Background(), tr, []string{"codex"}, executor.Request{Model: model}, keeperTestOptions(), q, nil)
				return err
			},
		},
		{
			name:     "responses_previous_response_id_unfollowable",
			protocol: keeperpin.Responses,
			provider: "gemini",
			host:     "generativelanguage.googleapis.com",
			makeAuth: func(id string) *Auth { return geminiAPIKeyAuth(id, "AIza-fp-prev") },
			terms:    keeperpin.Terms{},
			run: func(t *testing.T, f *keeperRaceFixture, exec *keeperTestExecutor, _ *Auth, tr *KeeperTurn, q keeperpin.Quote) error {
				req := executor.Request{Model: model, Payload: []byte(`{"previous_response_id":"resp_123"}`)}
				_, err := f.manager.ExecuteKeeper(context.Background(), tr, []string{"gemini"}, req, keeperTestOptions(), q, nil)
				if exec.execCalls.Load() != 0 {
					t.Fatalf("previous_response_id reached executor: execCalls=%d, want 0", exec.execCalls.Load())
				}
				return err
			},
		},
		{
			name:     "pinned_auth_metadata_owner_mismatch",
			protocol: keeperpin.Messages,
			provider: "claude",
			host:     "api.anthropic.com",
			makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-fp-9") },
			terms:    keeperpin.Terms{Retention: "5m"},
			run: func(_ *testing.T, f *keeperRaceFixture, _ *keeperTestExecutor, _ *Auth, tr *KeeperTurn, q keeperpin.Quote) error {
				opts := executor.Options{Metadata: map[string]any{executor.PinnedAuthMetadataKey: "other-auth-id"}}
				_, err := f.manager.ExecuteKeeper(context.Background(), tr, []string{"claude"}, executor.Request{Model: model}, opts, q, nil)
				return err
			},
		},
		{
			name:     "wire_signer_mismatch_at_admit",
			protocol: keeperpin.Messages,
			provider: "claude",
			host:     "api.anthropic.com",
			makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-fp-10") },
			terms:    keeperpin.Terms{Retention: "5m"},
			run: func(_ *testing.T, f *keeperRaceFixture, exec *keeperTestExecutor, _ *Auth, tr *KeeperTurn, q keeperpin.Quote) error {
				exec.wireFn = func(_ context.Context, _ *Auth, _ executor.Request, _ executor.Options) *keeperpin.Wire {
					return keeperWire(model, "api.anthropic.com", "signer-different", "", keeperpin.Terms{Retention: "5m"})
				}
				_, err := f.manager.ExecuteKeeper(context.Background(), tr, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), q, nil)
				return err
			},
		},
		{
			name:     "wire_previous_mismatch_at_admit",
			protocol: keeperpin.Messages,
			provider: "claude",
			host:     "api.anthropic.com",
			makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-fp-11") },
			terms:    keeperpin.Terms{Retention: "5m"},
			run: func(_ *testing.T, f *keeperRaceFixture, exec *keeperTestExecutor, _ *Auth, tr *KeeperTurn, q keeperpin.Quote) error {
				exec.wireFn = func(_ context.Context, _ *Auth, _ executor.Request, _ executor.Options) *keeperpin.Wire {
					w := keeperWire(model, "api.anthropic.com", "signer-1", "", keeperpin.Terms{Retention: "5m"})
					w.Previous = "msg_unexpected"
					return w
				}
				_, err := f.manager.ExecuteKeeper(context.Background(), tr, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), q, nil)
				return err
			},
		},
		{
			name:     "context_canceled_before_admit",
			protocol: keeperpin.Messages,
			provider: "claude",
			host:     "api.anthropic.com",
			makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-fp-12") },
			terms:    keeperpin.Terms{Retention: "5m"},
			run: func(_ *testing.T, f *keeperRaceFixture, exec *keeperTestExecutor, _ *Auth, tr *KeeperTurn, q keeperpin.Quote) error {
				ctx, cancel := context.WithCancel(context.Background())
				exec.beforeAdmit = func(_ context.Context, _ *Auth, _ *keeperpin.Attempt) {
					cancel()
				}
				_, err := f.manager.ExecuteKeeper(ctx, tr, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), q, nil)
				return err
			},
		},
		{
			name:     "pending_overflow_blocks_admit",
			protocol: keeperpin.Messages,
			provider: "claude",
			host:     "api.anthropic.com",
			makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-fp-13") },
			terms:    keeperpin.Terms{Retention: "5m"},
			run: func(_ *testing.T, f *keeperRaceFixture, exec *keeperTestExecutor, _ *Auth, tr *KeeperTurn, q keeperpin.Quote) error {
				exec.beforeAdmit = func(_ context.Context, _ *Auth, _ *keeperpin.Attempt) {
					f.manager.keeperAnswers.mu.Lock()
					f.manager.keeperAnswers.overflow = 1
					f.manager.keeperAnswers.mu.Unlock()
				}
				_, err := f.manager.ExecuteKeeper(context.Background(), tr, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), q, nil)
				return err
			},
		},
		{
			name:     "prepare_request_error_refuses_before_send",
			protocol: keeperpin.Messages,
			provider: "claude",
			host:     "api.anthropic.com",
			makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-fp-14") },
			terms:    keeperpin.Terms{Retention: "5m"},
			run: func(_ *testing.T, f *keeperRaceFixture, exec *keeperTestExecutor, _ *Auth, tr *KeeperTurn, q keeperpin.Quote) error {
				exec.prepareFn = func(_ context.Context, _ *Auth) (*Auth, error) {
					return nil, errors.New("prepare failed")
				}
				_, err := f.manager.ExecuteKeeper(context.Background(), tr, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), q, nil)
				return err
			},
		},
		{
			name:     "executor_returning_without_admit_refuses",
			protocol: keeperpin.Messages,
			provider: "claude",
			host:     "api.anthropic.com",
			makeAuth: func(id string) *Auth { return claudeAPIKeyAuth(id, "sk-ant-fp-15") },
			terms:    keeperpin.Terms{Retention: "5m"},
			run: func(_ *testing.T, f *keeperRaceFixture, exec *keeperTestExecutor, _ *Auth, tr *KeeperTurn, q keeperpin.Quote) error {
				exec.beforeAdmit = func(_ context.Context, _ *Auth, attempt *keeperpin.Attempt) {
					attempt.Admit = nil
				}
				_, err := f.manager.ExecuteKeeper(context.Background(), tr, []string{"claude"}, executor.Request{Model: model}, keeperTestOptions(), q, nil)
				return err
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newKeeperRaceFixture(t)
			f.entryName.Store(entry)
			exec := &keeperTestExecutor{provider: tc.provider, host: tc.host}
			f.manager.RegisterExecutor(exec)

			acct := f.registerAuth(tc.makeAuth("fp-"+tc.name), model)
			wire := keeperWire(model, tc.host, "signer-1", "", tc.terms)
			turn, quote := f.recordRow("caller-fp", model, tc.protocol, "sess-fp", acct, wire, entry)
			exec.wireFn = func(_ context.Context, _ *Auth, _ executor.Request, _ executor.Options) *keeperpin.Wire {
				return keeperWire(model, tc.host, "signer-1", "", tc.terms)
			}

			err := tc.run(t, f, exec, acct, turn, quote)
			if !errors.Is(err, keeperpin.ErrRefused) {
				t.Fatalf("%s: err = %v, want ErrRefused", tc.name, err)
			}
			if sends := exec.sends.Load(); sends != 0 {
				t.Fatalf("%s: upstream sends = %d, want 0", tc.name, sends)
			}
		})
	}

	t.Run("responses_gemini_previous_response_id_control", func(t *testing.T) {
		const geminiModel = "gemini-2.5-pro"
		const geminiEntry = "google/gemini-2.5-pro"
		terms := keeperpin.Terms{}

		f := newKeeperRaceFixture(t)
		f.entryName.Store(geminiEntry)
		exec := &keeperTestExecutor{provider: "gemini", host: "generativelanguage.googleapis.com"}
		exec.wireFn = func(_ context.Context, _ *Auth, _ executor.Request, _ executor.Options) *keeperpin.Wire {
			return keeperWire(geminiModel, "generativelanguage.googleapis.com", "signer-1", "", terms)
		}
		f.manager.RegisterExecutor(exec)

		acct := f.registerAuth(geminiAPIKeyAuth("fp-gemini-prev-ctrl", "AIza-fp-prev-ctrl"), geminiModel)
		wire := keeperWire(geminiModel, "generativelanguage.googleapis.com", "signer-1", "", terms)
		turn, quote := f.recordRow("caller-fp-ctrl", geminiModel, keeperpin.Responses, "sess-fp-ctrl", acct, wire, geminiEntry)

		// Control without previous_response_id succeeds and sends once.
		res, err := f.manager.ExecuteKeeper(context.Background(), turn, []string{"gemini"}, executor.Request{Model: geminiModel, Payload: []byte(`{"input":"hello"}`)}, keeperTestOptions(), quote, nil)
		if err != nil {
			t.Fatalf("Gemini Responses control without previous_response_id failed: %v", err)
		}
		if res.Winner == nil || res.Winner.AuthID != acct.ID || res.Winner.Model != geminiModel {
			t.Fatalf("unexpected Gemini control winner: %+v", res.Winner)
		}
		res.Finish()
		if exec.execCalls.Load() != 1 || exec.sends.Load() != 1 {
			t.Fatalf("control execCalls=%d sends=%d, want 1/1", exec.execCalls.Load(), exec.sends.Load())
		}

		// Same turn, quote, and matching terms with previous_response_id refuses
		// at protocol.previous with zero additional executor calls or sends.
		_, err = f.manager.ExecuteKeeper(context.Background(), turn, []string{"gemini"}, executor.Request{Model: geminiModel, Payload: []byte(`{"previous_response_id":"resp_123"}`)}, keeperTestOptions(), quote, nil)
		if !errors.Is(err, keeperpin.ErrRefused) {
			t.Fatalf("Gemini Responses with previous_response_id err = %v, want ErrRefused", err)
		}
		if exec.execCalls.Load() != 1 || exec.sends.Load() != 1 {
			t.Fatalf("previous_response_id invoked executor: execCalls=%d sends=%d, want unchanged 1/1", exec.execCalls.Load(), exec.sends.Load())
		}
	})
}
