package cliproxy

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/handlers/management"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

func resetProvimuxLiveListNotes() {
	provimuxLiveListNotes.mu.Lock()
	provimuxLiveListNotes.notes = make(map[string]provimuxLiveListNote)
	provimuxLiveListNotes.mu.Unlock()
}

func provimuxLiveTestReset(t *testing.T) {
	t.Helper()
	resetLiveModelLists()
	resetProvimuxLiveListNotes()
	t.Cleanup(func() {
		resetLiveModelLists()
		resetProvimuxLiveListNotes()
	})
}

// provimuxLiveClock sets the store's clock to now for this test. The store holds a list for 7 days
// after its fetch (liveModelListMaxAge), so a list fetched at a fixed instant is held on any date only
// when the clock is the test's, never today's.
func provimuxLiveClock(t *testing.T, now time.Time) {
	t.Helper()
	prevNow := liveModelListNow
	liveModelListNow = func() time.Time { return now }
	t.Cleanup(func() { liveModelListNow = prevNow })
}

func provimuxLiveLogin(id, provider string) *coreauth.Auth {
	return &coreauth.Auth{ID: id, Provider: provider,
		Attributes: map[string]string{"auth_kind": "oauth"},
		Metadata:   map[string]any{"email": id + "@example.com"}}
}

func TestProvimuxLiveListStateCovered(t *testing.T) {
	provimuxLiveTestReset(t)
	source := provimuxLiveListSource{}
	for _, provider := range liveModelListProviders() {
		auth := provimuxLiveLogin("pmx-"+provider, provider)
		if provider == "gemini" {
			// Gemini has no login here: a key on Google's own host is asked.
			auth = &coreauth.Auth{ID: "pmx-gemini-key", Provider: "gemini", Attributes: map[string]string{"api_key": "k"}}
		}
		if !source.state(auth).covered {
			t.Fatalf("%s not covered", provider)
		}
	}
	ownHost := &coreauth.Auth{ID: "pmx-gemini-own", Provider: "gemini", Attributes: map[string]string{"api_key": "k", "base_url": "https://gemini.internal.example"}}
	if source.state(ownHost).covered {
		t.Fatal("a Gemini key with its own base URL must never be asked")
	}
	key := &coreauth.Auth{ID: "pmx-key", Provider: "claude", Attributes: map[string]string{"api_key": "k"}}
	for name, auth := range map[string]*coreauth.Auth{"claude api key": key, "gemini login": provimuxLiveLogin("pmx-gemini", "gemini")} {
		if source.state(auth).covered {
			t.Fatalf("%s covered", name)
		}
	}
}

func TestProvimuxLiveListStateAfterPut(t *testing.T) {
	provimuxLiveTestReset(t)
	auth := provimuxLiveLogin("pmx-put", "claude")
	// date-safe: the store's clock is set to it.
	now := time.Date(2026, 11, 19, 16, 10, 44, 0, time.UTC)
	provimuxLiveClock(t, now)
	liveModelLists.put(auth.ID, liveModelList{identity: liveModelListIdentity(auth), ids: map[string]struct{}{"a": {}, "b": {}}, fetchedAt: now})
	state := provimuxLiveListSource{}.state(auth)
	if !state.hasList || !state.fetchedAt.Equal(now) || state.listedModels != 2 || state.failure != nil || state.fetching {
		t.Fatalf("state after put = %+v", state)
	}
	other := provimuxLiveLogin("pmx-put", "claude")
	other.Metadata["email"] = "someone-else@example.com"
	if (provimuxLiveListSource{}).state(other).hasList {
		t.Fatal("a list of another account counts as held")
	}
}

// provimuxFail does what the fetcher does on a failed fetch.
func provimuxFail(auth *coreauth.Auth, now time.Time, err error) {
	liveModelLists.fail(auth.ID, liveModelListCredential(auth), now)
	noteLiveModelListFailure(auth.ID, liveModelListIdentity(auth), err)
}

func TestProvimuxLiveListStateAfterFail(t *testing.T) {
	provimuxLiveTestReset(t)
	auth := provimuxLiveLogin("pmx-fail", "codex")
	// date-safe: failure times; the store compares them with no clock.
	now := time.Date(2026, 11, 19, 17, 58, 2, 0, time.UTC)
	for _, tc := range []struct {
		err      error
		category string
		status   int
	}{
		{errors.New("HTTP 401 from /private-gateway/tenant-a/v1/models"), "http_status", 401},
		{errors.New("claude model list: invalid JSON"), "invalid_response", 0},
		{errors.New("codex returned no models"), "invalid_response", 0},
		{fmt.Errorf("prepare credentials: %w", errors.New(`meta key exchange: HTTP 403 {"error":"secret-body"}`)), "credentials", 0},
		{&url.Error{Op: "Get", URL: "https://gw.internal/private/v1/models", Err: errors.New("connection refused")}, "network", 0},
		{errors.New("no claude executor"), "other", 0},
	} {
		provimuxFail(auth, now, tc.err)
		state := provimuxLiveListSource{}.state(auth)
		if state.failure == nil {
			t.Fatalf("%v: state = %+v", tc.err, state)
		}
		if !state.failure.At.Equal(now) || state.failure.Category != tc.category || state.failure.HTTPStatus != tc.status {
			t.Fatalf("%v: failure = %+v, want %s/%d", tc.err, state.failure, tc.category, tc.status)
		}
	}
}

// The failure is the account's: another account in the same auth file waits for the retry the
// fetcher enforces on the file, without inheriting the failure.
func TestProvimuxLiveListStateReplacedAccount(t *testing.T) {
	provimuxLiveTestReset(t)
	// date-safe: failure times; the store compares them with no clock.
	old := provimuxLiveLogin("pmx-replaced", "claude")
	now := time.Date(2026, 11, 19, 17, 0, 0, 0, time.UTC)
	provimuxFail(old, now, errors.New("HTTP 401 from /v1/models"))
	replacement := provimuxLiveLogin("pmx-replaced", "claude")
	replacement.Metadata["email"] = "someone-else@example.com"
	state := provimuxLiveListSource{}.state(replacement)
	if state.failure != nil || state.hasList {
		t.Fatalf("replacement state = %+v (failure %+v)", state, state.failure)
	}
	if (provimuxLiveListSource{}).state(old).failure == nil {
		t.Fatal("the old account's own failure is gone")
	}
}

func TestProvimuxLiveListStateFailureWithoutNote(t *testing.T) {
	provimuxLiveTestReset(t)
	// date-safe: failure times; the store compares them with no clock.
	auth := provimuxLiveLogin("pmx-nonote", "meta")
	now := time.Date(2026, 11, 19, 17, 0, 0, 0, time.UTC)
	liveModelLists.fail(auth.ID, liveModelListCredential(auth), now)
	state := provimuxLiveListSource{}.state(auth)
	if state.failure != nil {
		t.Fatalf("a retry without a note of this account = %+v", state)
	}
}

func TestProvimuxLiveListSuccessClearsFailure(t *testing.T) {
	provimuxLiveTestReset(t)
	auth := provimuxLiveLogin("pmx-clear", "claude")
	// date-safe: the store's clock is set to a minute later, when the list is fetched.
	now := time.Date(2026, 11, 19, 17, 0, 0, 0, time.UTC)
	provimuxLiveClock(t, now.Add(time.Minute))
	provimuxFail(auth, now, errors.New("HTTP 500 from /v1/models"))
	liveModelLists.put(auth.ID, liveModelList{identity: liveModelListIdentity(auth), ids: map[string]struct{}{"a": {}}, fetchedAt: now.Add(time.Minute)})
	if state := (provimuxLiveListSource{}).state(auth); state.failure != nil || !state.hasList {
		t.Fatalf("state after success = %+v", state)
	}
	if n := provimuxLiveListNoteCount(); n != 0 {
		t.Fatalf("notes kept after success: %d", n)
	}
}

func provimuxLiveListNoteCount() int {
	provimuxLiveListNotes.mu.Lock()
	defer provimuxLiveListNotes.mu.Unlock()
	return len(provimuxLiveListNotes.notes)
}

// Notes of removed logins go on the pruner's next tick, with no read and no new failure.
func TestProvimuxLiveListNotePrunerWithoutPolling(t *testing.T) {
	// date-safe: failure times; the store compares them with no clock.
	provimuxLiveTestReset(t)
	now := time.Date(2026, 11, 19, 17, 0, 0, 0, time.UTC)
	for i := 0; i < 1000; i++ {
		provimuxFail(provimuxLiveLogin(fmt.Sprintf("pmx-unpolled-%d", i), "claude"), now, errors.New("HTTP 401 from /v1/models"))
	}
	liveModelLists.forget(map[string]struct{}{})
	if n := provimuxLiveListNoteCount(); n != 1000 {
		t.Fatalf("notes before the tick = %d, want 1000", n)
	}
	tick := make(chan time.Time)
	done := make(chan struct{})
	go func() {
		provimuxRunNotePruner(tick)
		close(done)
	}()
	tick <- now
	tick <- now // returns once the first prune has finished
	close(tick)
	<-done
	if n := provimuxLiveListNoteCount(); n != 0 {
		t.Fatalf("notes after the tick = %d, want 0", n)
	}
}

// Notes of removed logins also go at the next read.
func TestProvimuxLiveListNotesOfRemovedLogins(t *testing.T) {
	// date-safe: failure times; the store compares them with no clock.
	provimuxLiveTestReset(t)
	now := time.Date(2026, 11, 19, 17, 0, 0, 0, time.UTC)
	for i := 0; i < 1000; i++ {
		provimuxFail(provimuxLiveLogin(fmt.Sprintf("pmx-removed-%d", i), "claude"), now, errors.New("HTTP 401 from /v1/models"))
	}
	liveModelLists.forget(map[string]struct{}{})
	provimuxLiveListSource{}.state(provimuxLiveLogin("pmx-other", "claude"))
	if n := provimuxLiveListNoteCount(); n != 0 {
		t.Fatalf("notes of removed logins kept: %d", n)
	}
}

// A newer failure recorded between two reads is reported whole by the second read.
func TestProvimuxLiveListNewerFailureSurvivesReads(t *testing.T) {
	// date-safe: failure times; the store compares them with no clock.
	provimuxLiveTestReset(t)
	auth := provimuxLiveLogin("pmx-newer", "claude")
	first := time.Date(2026, 11, 19, 17, 0, 0, 0, time.UTC)
	provimuxFail(auth, first, errors.New("HTTP 500 from /v1/models"))
	provimuxLiveListSource{}.state(auth)
	liveModelLists.fail(auth.ID, liveModelListCredential(auth), first.Add(time.Hour)) // a newer failure: the old note no longer matches
	if state := (provimuxLiveListSource{}).state(auth); state.failure != nil {
		t.Fatalf("an older failure's note reported for a newer failure: %+v", state.failure)
	}
	noteLiveModelListFailure(auth.ID, liveModelListIdentity(auth), errors.New("HTTP 401 from /v1/models"))
	state := provimuxLiveListSource{}.state(auth)
	if state.failure == nil || state.failure.HTTPStatus != 401 || !state.failure.At.Equal(first.Add(time.Hour)) {
		t.Fatalf("newer failure = %+v", state.failure)
	}
}

func TestProvimuxLiveListStateInFlight(t *testing.T) {
	provimuxLiveTestReset(t)
	auth := provimuxLiveLogin("pmx-flight", "claude")
	if !liveModelLists.start(auth.ID) {
		t.Fatal("start")
	}
	if !(provimuxLiveListSource{}).state(auth).fetching {
		t.Fatal("running fetch not reported")
	}
	liveModelLists.finish(auth.ID, liveModelListCredential(auth))
	if (provimuxLiveListSource{}).state(auth).fetching {
		t.Fatal("finished fetch still reported")
	}
}

// Registered at init: in this binary, which links sdk/cliproxy, model-lists answers 200, not 503.
func TestProvimuxModelListSourceRegisteredAtInit(t *testing.T) {
	gin.SetMode(gin.TestMode)
	recorder := httptest.NewRecorder()
	ctx, _ := gin.CreateTestContext(recorder)
	ctx.Request = httptest.NewRequest(http.MethodGet, "/v8/management/provimux/model-lists", nil)
	management.NewHandlerWithoutConfigFilePath(&config.Config{}, nil).ProvimuxModelLists(ctx)
	if recorder.Code != http.StatusOK {
		t.Fatalf("status = %d, want 200: %s", recorder.Code, recorder.Body.String())
	}
}

// End to end through the fetcher: a 401 from the provider becomes the failure the page shows.
func TestProvimuxLiveListFetcherRecordsFailure(t *testing.T) {
	provimuxLiveTestReset(t)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "token expired", http.StatusUnauthorized)
	}))
	defer server.Close()
	cfg := &config.Config{}
	cfg.Models.LiveLists = new(true)
	svc := &Service{cfg: cfg, coreManager: coreauth.NewManager(nil, nil, nil)}
	executor := &liveListExecutor{provider: "claude"}
	svc.coreManager.RegisterExecutor(executor)
	auth, errRegister := svc.coreManager.Register(t.Context(), &coreauth.Auth{ID: "pmx-e2e", Provider: "claude",
		Attributes: map[string]string{"auth_kind": "oauth", "base_url": server.URL},
		Metadata:   map[string]any{"email": "ada@example.com"}})
	if errRegister != nil {
		t.Fatal(errRegister)
	}
	svc.refreshLiveModelLists(t.Context(), true)
	liveModelLists.fetches.Wait()
	state := provimuxLiveListSource{}.state(auth)
	if state.hasList || state.failure == nil || state.failure.HTTPStatus != http.StatusUnauthorized || state.failure.Category != "http_status" {
		t.Fatalf("state after a 401 = %+v (failure %+v)", state, state.failure)
	}
}

// provimuxTokenExecutor refuses the access token "expired" and lists one model for any other.
type provimuxTokenExecutor struct {
	coreauth.ProviderExecutor
	calls  atomic.Int32
	during func()
}

func (*provimuxTokenExecutor) Identifier() string { return "claude" }

func (e *provimuxTokenExecutor) HttpRequest(_ context.Context, auth *coreauth.Auth, _ *http.Request) (*http.Response, error) {
	e.calls.Add(1)
	if e.during != nil {
		e.during()
	}
	status := http.StatusOK
	if auth.Metadata["access_token"] == "expired" {
		status = http.StatusUnauthorized
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"pmx-listed-model"}],"has_more":false}`))}, nil
}

// provimuxWoken takes the pending wake of the refresh loop, if there is one.
func provimuxWoken() bool {
	select {
	case <-liveModelLists.wake:
		return true
	default:
		return false
	}
}

func provimuxUseToken(t *testing.T, svc *Service, auth *coreauth.Auth, token string) *coreauth.Auth {
	t.Helper()
	refreshed := auth.Clone()
	refreshed.Metadata["access_token"] = token
	updated, err := svc.coreManager.Update(context.Background(), refreshed)
	if err != nil {
		t.Fatal(err)
	}
	return updated
}

// A failed list is asked for again as soon as the login has another token, with or without a list
// already held, and never before the retry time while the token is the same.
func TestProvimuxLiveListRetriesWithNewCredential(t *testing.T) {
	for _, held := range []bool{false, true} {
		t.Run(fmt.Sprintf("held=%v", held), func(t *testing.T) {
			provimuxLiveTestReset(t)
			executor := &provimuxTokenExecutor{}
			svc, auth := provimuxService(t, provimuxOn(), executor, provimuxLiveLogin("pmx-relogin", "claude"))
			if held {
				provimuxRefresh(svc, executor, true)
			}
			auth = provimuxUseToken(t, svc, auth, "expired")
			provimuxRefresh(svc, executor, true)
			state := provimuxLiveListSource{}.state(auth)
			if state.hasList != held || state.failure == nil || state.failure.HTTPStatus != http.StatusUnauthorized {
				t.Fatalf("state after a 401 = %+v (failure %+v)", state, state.failure)
			}
			provimuxWoken()
			failed := executor.calls.Load()

			svc.registerModelsForAuth(t.Context(), auth)
			if woken := provimuxWoken(); woken && held {
				t.Fatal("the same token asked for a fetch")
			}
			provimuxRefresh(svc, executor, false)
			if got := executor.calls.Load(); got != failed {
				t.Fatalf("the same token was tried again before its retry time: %d calls, want %d", got, failed)
			}

			auth = provimuxUseToken(t, svc, auth, "refreshed")
			svc.registerModelsForAuth(t.Context(), auth)
			if !provimuxWoken() {
				t.Fatal("a new token must ask for a fetch at once")
			}
			provimuxRefresh(svc, executor, false)
			if got := executor.calls.Load(); got != failed+1 {
				t.Fatalf("calls = %d, want %d", got, failed+1)
			}
			if state = (provimuxLiveListSource{}).state(auth); !state.hasList || state.failure != nil {
				t.Fatalf("state after the retry = %+v (failure %+v)", state, state.failure)
			}
			if provimuxWoken() {
				t.Fatal("a successful retry asked for another fetch")
			}
		})
	}
}

// A token refreshed while the old one was being refused is tried right after, not at the next scan.
func TestProvimuxLiveListRetriesTokenRefreshedDuringFetch(t *testing.T) {
	provimuxLiveTestReset(t)
	executor := &provimuxTokenExecutor{}
	login := provimuxLiveLogin("pmx-midfetch", "claude")
	login.Metadata["access_token"] = "expired"
	svc, auth := provimuxService(t, provimuxOn(), executor, login)
	executor.during = func() {
		executor.during = nil
		svc.registerModelsForAuth(context.Background(), provimuxUseToken(t, svc, auth, "refreshed"))
		provimuxWoken() // the loop wakes now and skips the login: its fetch still runs
	}
	provimuxRefresh(svc, executor, false)
	if !provimuxWoken() {
		t.Fatal("the refreshed token was left for the next scan")
	}
	provimuxRefresh(svc, executor, false)
	if state := (provimuxLiveListSource{}).state(auth); executor.calls.Load() != 2 || !state.hasList || state.failure != nil {
		t.Fatalf("after %d calls: state = %+v (failure %+v)", executor.calls.Load(), state, state.failure)
	}
}

// provimuxStatusExecutor answers the model-list request with a fixed status.
type provimuxStatusExecutor struct {
	coreauth.ProviderExecutor
	status int
}

func (provimuxStatusExecutor) Identifier() string { return "claude" }

func (e provimuxStatusExecutor) HttpRequest(context.Context, *coreauth.Auth, *http.Request) (*http.Response, error) {
	return &http.Response{StatusCode: e.status, Body: io.NopCloser(strings.NewReader(`{"data":[{"id":"pmx-listed-model"}],"has_more":false}`))}, nil
}

// A forced refresh that ends 250 ms after the click reads, on the wire, as later than the click:
// the console waits for fetched_at or last_failure.at after its click.
func TestProvimuxLiveListRefreshLaterThanClick(t *testing.T) {
	for _, status := range []int{http.StatusOK, http.StatusUnauthorized} {
		t.Run(http.StatusText(status), func(t *testing.T) {
			provimuxLiveTestReset(t)
			// date-safe: the store's clock is set to it plus 250 ms.
			click := time.Date(2026, 11, 19, 10, 0, 0, 200_000_000, time.UTC)
			done := click.Add(250 * time.Millisecond)
			prevNow := liveModelListNow
			liveModelListNow = func() time.Time { return done }
			t.Cleanup(func() { liveModelListNow = prevNow })
			cfg := &config.Config{}
			cfg.Models.LiveLists = new(true)
			svc := &Service{cfg: cfg, coreManager: coreauth.NewManager(nil, nil, nil)}
			svc.coreManager.RegisterExecutor(provimuxStatusExecutor{status: status})
			auth, errRegister := svc.coreManager.Register(t.Context(), provimuxLiveLogin("pmx-click", "claude"))
			if errRegister != nil {
				t.Fatal(errRegister)
			}
			t.Cleanup(func() { registry.GetGlobalRegistry().UnregisterClient(auth.ID) })
			svc.refreshLiveModelLists(t.Context(), true)
			liveModelLists.fetches.Wait()

			gin.SetMode(gin.TestMode)
			recorder := httptest.NewRecorder()
			ctx, _ := gin.CreateTestContext(recorder)
			ctx.Request = httptest.NewRequest(http.MethodGet, "/v8/management/provimux/model-lists", nil)
			management.NewHandlerWithoutConfigFilePath(cfg, svc.coreManager).ProvimuxModelLists(ctx)
			var body struct {
				Logins []struct {
					Live struct {
						Fetching    bool    `json:"fetching"`
						FetchedAt   *string `json:"fetched_at"`
						LastFailure *struct {
							At string `json:"at"`
						} `json:"last_failure"`
					} `json:"live"`
				} `json:"logins"`
			}
			if errDecode := json.Unmarshal(recorder.Body.Bytes(), &body); errDecode != nil || len(body.Logins) != 1 {
				t.Fatalf("decode %s: %v", recorder.Body.String(), errDecode)
			}
			row := body.Logins[0].Live
			field := ""
			switch {
			case status == http.StatusOK && row.FetchedAt != nil:
				field = *row.FetchedAt
			case status != http.StatusOK && row.LastFailure != nil:
				field = row.LastFailure.At
			default:
				t.Fatalf("no completion field in %s", recorder.Body.String())
			}
			at, errParse := time.Parse(time.RFC3339Nano, field)
			if errParse != nil || row.Fetching || !at.After(click) || !at.Equal(done) {
				t.Fatalf("click=%s done=%s wire=%s fetching=%v: not recognised as later than the click",
					click.Format(time.RFC3339Nano), done.Format(time.RFC3339Nano), field, row.Fetching)
			}
		})
	}
}

// The first failure starts the production pruner, which then drops notes of removed logins on its
// own clock. Fails if the startup in noteLiveModelListFailure is removed.
func TestProvimuxLiveListPrunerStartsOnFirstFailure(t *testing.T) {
	// date-safe: failure times; the store compares them with no clock.
	provimuxLiveTestReset(t)
	tick := make(chan time.Time)
	prevTick := provimuxNotePrunerTick
	provimuxNotePrunerTick = func() <-chan time.Time { return tick }
	provimuxNotePrunerOnce = sync.Once{}
	t.Cleanup(func() {
		provimuxNotePrunerTick = prevTick
		close(tick) // ends the test's pruner
	})
	now := time.Date(2026, 11, 19, 17, 0, 0, 0, time.UTC)
	for i := 0; i < 1000; i++ {
		provimuxFail(provimuxLiveLogin(fmt.Sprintf("pmx-started-%d", i), "claude"), now, errors.New("HTTP 401 from /v1/models"))
	}
	liveModelLists.forget(map[string]struct{}{})
	for i := 0; i < 2; i++ { // the second send returns once the first prune has finished
		select {
		case tick <- now:
		case <-time.After(5 * time.Second):
			t.Fatal("no pruner was started by the first failure")
		}
	}
	if n := provimuxLiveListNoteCount(); n != 0 {
		t.Fatalf("notes after the production pruner's tick = %d, want 0", n)
	}
}
