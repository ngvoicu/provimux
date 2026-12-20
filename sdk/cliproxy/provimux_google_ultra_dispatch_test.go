package cliproxy

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestProvimuxUltraRebind401(t *testing.T) {
	for _, mode := range []string{"prefix", "alias"} {
		for _, change := range []string{"unchanged", "reduced", "removed", "disabled", "deleted", "replace"} {
			for _, stream := range []bool{false, true} {
				for _, path := range []string{"/v1beta/interactions", "/v1/responses"} {
					t.Run(fmt.Sprintf("%s/%s/stream=%t%s", mode, change, stream, path), func(t *testing.T) {
						testUltraRetry(t, mode, change, path, stream, false)
					})
				}
			}
		}
	}
}

// Report the transport's 401 on the first stream chunk to exercise the
// separate bootstrap retry inside the conductor.
type bootstrap401Executor struct {
	coreauth.ProviderExecutor
	delivered atomic.Bool
}

func (e *bootstrap401Executor) ExecuteStream(ctx context.Context, a *coreauth.Auth, req executor.Request, opts executor.Options) (*executor.StreamResult, error) {
	stream, err := e.ProviderExecutor.ExecuteStream(ctx, a, req, opts)
	if err == nil {
		return stream, nil
	}
	e.delivered.Store(true)
	ch := make(chan executor.StreamChunk, 1)
	ch <- executor.StreamChunk{Err: err}
	close(ch)
	return &executor.StreamResult{Chunks: ch}, nil
}

func TestProvimuxUltraBootstrap401(t *testing.T) {
	for _, change := range []string{"reduced", "removed", "replace"} {
		t.Run(change, func(t *testing.T) {
			testUltraRetry(t, "prefix", change, "/v1/responses", true, true)
		})
	}
}

func testUltraRetry(t *testing.T, mode, change, path string, stream, bootstrap bool) {
	const model = "gemini-helium"
	h, wire, pd := ultraDiscovery(t, ultraPlan(model))
	s := h.service
	a, route := registerUltraRoute(t, h, model, mode)
	var wrapper bootstrap401Executor
	if bootstrap {
		base, ok := s.coreManager.Executor(a.Provider)
		if !ok {
			t.Fatal("missing Ultra executor")
		}
		wrapper.ProviderExecutor = base
		s.coreManager.RegisterExecutor(&wrapper)
	}
	// Rotate the token and publish the next plan before the executor receives
	// the 401. The manager should retry using the concurrent refresh.
	h.stand.refusal = `{"error":{"code":401,"status":"UNAUTHENTICATED","message":"expired"}}`
	h.stand.status = func(_ *http.Request, n int) (int, http.Header) {
		if n != 0 {
			return 0, nil
		}
		updated := a.Clone()
		updated.Metadata["access_token"] = "rotated-example"
		if change == "replace" {
			updated.Metadata["account_id"] = "different-google-subject"
		}
		if _, err := s.coreManager.Update(t.Context(), updated); err != nil {
			t.Errorf("rotate token: %v", err)
		}
		plan := ultraPlan(model)
		switch change {
		case "reduced":
			plan.Readings[0].EffortLevels = []string{"low", "medium"}
		case "removed":
			plan = ultraPlan()
		}
		pd.serveListings("", time.Now().Add(-time.Minute), plan)
		s.refreshProvimuxReadingsNow(t.Context(), s.currentConfig())
		switch change {
		case "disabled":
			updated.Disabled, updated.Status = true, coreauth.StatusDisabled
			s.applyCoreAuthAddOrUpdate(t.Context(), updated)
		case "deleted":
			s.applyCoreAuthRemoval(t.Context(), a.ID)
		}
		rows := GlobalModelRegistry().GetModelsForClient(a.ID)
		current, found := s.coreManager.GetByID(a.ID)
		if change == "replace" && (!found || current.RegistrationEpoch != a.RegistrationEpoch ||
			current.Metadata["account_id"] == a.Metadata["account_id"] || len(rows) == 0) {
			t.Error("expected a new Google account at the same epoch with the same route")
		}
		if change == "disabled" && (!found || !current.Disabled) || change == "deleted" && found {
			t.Errorf("login change %s was not applied", change)
		}
		if change == "reduced" && (len(rows) != 1 || rows[0].Thinking == nil || !slices.Equal(rows[0].Thinking.Levels, plan.Readings[0].EffortLevels)) {
			t.Error("reduced plan was not installed")
		}
		if (change == "removed" || change == "disabled" || change == "deleted") && len(rows) != 0 {
			t.Error("withdrawn route still registered")
		}
		return http.StatusUnauthorized, nil
	}
	answer := h.post(path, ultraXHighBody(route, path, stream), nil)
	if bootstrap && !wrapper.delivered.Load() {
		t.Fatal("401 was not reported during stream bootstrap")
	}
	wire.mu.Lock()
	defer wire.mu.Unlock()
	wantLevels := []string{"xhigh"}
	wantStatus := http.StatusConflict
	switch change {
	case "unchanged":
		wantLevels = append(wantLevels, "xhigh")
		wantStatus = http.StatusOK
	case "reduced":
		wantStatus = http.StatusBadRequest
		if path == "/v1/responses" {
			wantLevels = append(wantLevels, "medium")
			wantStatus = http.StatusOK
		}
	case "deleted":
		wantStatus = http.StatusUnauthorized
	}
	if len(wire.seen) != len(wantLevels) || answer.status != wantStatus {
		t.Fatalf("got %d attempts, HTTP %d (%s), want %d attempts, HTTP %d", len(wire.seen), answer.status, answer.body, len(wantLevels), wantStatus)
	}
	for i, seen := range wire.seen {
		token := "provimux-test-ultra-token"
		if i == 1 {
			token = "rotated-example"
		}
		if seen.authorization != "Bearer "+token || seen.path != "/v1beta/interactions:createPerUserQuota" ||
			ojson.GetBytes(seen.body, "model").String() != model || ojson.GetBytes(seen.body, "generation_config.thinking_level").String() != wantLevels[i] {
			t.Fatalf("attempt %d: unexpected credential, path or request %s", i+1, seen.body)
		}
	}
}

func TestProvimuxUltraBeforeBind(t *testing.T) {
	// Argon has shared Gemini capabilities. Helium has no shared entry.
	for _, model := range []string{"gemini-4-argon", "gemini-helium"} {
		for _, native := range []bool{false, true} {
			for _, remove := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/native=%t/remove=%t", model, native, remove), func(t *testing.T) {
					testUltraBeforeBind(t, model, native, remove)
				})
			}
		}
	}
}

func testUltraBeforeBind(t *testing.T, model string, native, remove bool) {
	h, wire, pd := ultraDiscovery(t, ultraPlan(model))
	a, route := registerUltraRoute(t, h, model, "prefix")
	path, format := "/v1/responses", translator.FormatOpenAIResponse
	if native {
		path, format = "/v1beta/interactions", translator.FormatInteractions
	}
	body := []byte(ultraXHighBody(route, path, false))
	intercepted := false
	opts := executor.Options{SourceFormat: format, OriginalRequest: body, Metadata: map[string]any{}}
	opts.RequestAfterAuthInterceptor = func(context.Context, executor.RequestAfterAuthInterceptRequest) executor.RequestAfterAuthInterceptResponse {
		intercepted = true
		if remove {
			pd.serveListings("", time.Now().Add(-time.Minute), ultraPlan())
			h.service.refreshProvimuxReadingsNow(t.Context(), h.service.currentConfig())
			ultraRegistered(t, a)
		}
		return executor.RequestAfterAuthInterceptResponse{}
	}
	_, err := h.service.coreManager.Execute(t.Context(), []string{a.Provider}, executor.Request{Model: route, Payload: body}, opts)
	if !intercepted {
		t.Fatal("selection interceptor not reached")
	}
	seen, _ := wire.last()
	if remove {
		if seen.path != "" || err == nil || !strings.Contains(err.Error(), "model_unavailable") {
			t.Fatalf("withdrawn route: sent %s, error %v", seen.body, err)
		}
	} else if err != nil || ojson.GetBytes(seen.body, "model").String() != model || ojson.GetBytes(seen.body, "generation_config.thinking_level").String() != "xhigh" {
		t.Fatalf("active route: sent %s, error %v", seen.body, err)
	}
}

func TestProvimuxUltraModelCooldown(t *testing.T) {
	const helium, neon = "gemini-helium", "gemini-4-neon"
	for _, tc := range []struct {
		status int
		next   string
	}{
		{http.StatusTooManyRequests, neon},
		{http.StatusServiceUnavailable, neon},
		{http.StatusTooManyRequests, helium},
	} {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d/%s/stream=%t", tc.status, tc.next, stream), func(t *testing.T) {
				testUltraModelCooldown(t, tc.status, tc.next, stream)
			})
		}
	}
}

func testUltraModelCooldown(t *testing.T, status int, next string, stream bool) {
	const helium, neon = "gemini-helium", "gemini-4-neon"
	h, wire, _ := ultraDiscovery(t, ultraPlan(helium, neon))
	s := h.service
	s.cfg.ForceModelPrefix = true
	login := ultraAccount("ultra-recovery.json", nil, nil)
	login.Prefix = "team"
	a := h.register(login)
	s.registerModelsForAuth(t.Context(), a)
	ultraRegistered(t, a, "team/"+helium, "team/"+neon)
	send := func(model string) sentAnswer {
		const path = "/v1/responses"
		return h.post(path, ultraXHighBody("team/"+model, path, stream), nil)
	}
	h.stand.refusal = fmt.Sprintf(`{"error":{"code":%d,"message":"temporary failure"}}`, status)
	h.stand.status = func(*http.Request, int) (int, http.Header) {
		return status, http.Header{"Retry-After": {"1"}}
	}
	first := send(helium)
	if first.status != status || len(h.stand.all()) != 1 {
		t.Fatalf("Helium got HTTP %d after %d sends, want one HTTP %d", first.status, len(h.stand.all()), status)
	}
	h.stand.reset()
	wire.reset()
	current, found := s.coreManager.GetByID(a.ID)
	if !found || current.Status != coreauth.StatusError || current.ModelStates[helium] == nil || coreauth.IsAuthAvailableForModel(current, helium, time.Now()) {
		t.Fatal("expected a model-specific Helium cooldown")
	}
	if next == helium {
		// Move only the recorded deadlines into the past. Keep the
		// aggregate error until the model gets its first success.
		state := current.ModelStates[helium]
		expired := time.Now().Add(-time.Minute)
		state.NextRetryAfter, state.Quota.NextRecoverAt = expired, expired
		current.NextRetryAfter, current.Quota.NextRecoverAt = expired, expired
		var err error
		current, err = s.coreManager.Update(t.Context(), current)
		if err != nil {
			t.Fatal(err)
		}
	}
	if current.Status != coreauth.StatusError || !coreauth.IsAuthAvailableForModel(current, next, time.Now()) {
		t.Fatalf("expected eligible %s under aggregate error, status %s", next, current.Status)
	}
	answer := send(next)
	h.checkSent(answer, a, "generativelanguage.googleapis.com", "google-ai-ultra/"+next)
	seen, _ := wire.last()
	if len(h.stand.all()) != 1 || ojson.GetBytes(seen.body, "model").String() != next ||
		ojson.GetBytes(seen.body, "generation_config.thinking_level").String() != "xhigh" ||
		ojson.GetBytes(seen.body, "stream").Bool() != stream {
		t.Fatalf("unexpected recovery request: %s", seen.body)
	}
}
