package cliproxy

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func liveDispatchHarness(t *testing.T) *sentHarness {
	t.Helper()
	provimuxLiveReset(t)
	provimuxPublishedReset(t)
	t.Setenv("WRITABLE_PATH", t.TempDir())
	return newSentHarness(t, "models:\n  live-lists: true\n  published-lists: false\nrouting:\n  retry:\n    same-account-retry: true\n")
}

func registerLiveDispatch(t *testing.T, h *sentHarness, provider, id, prefix string, models ...string) *coreauth.Auth {
	t.Helper()
	a := liveFirstAccount(t, provider, id)
	a.Prefix = prefix
	if provider == "claude" {
		a.Metadata["account_uuid"] = "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa"
		a.Metadata["organization_uuid"] = "11111111-1111-4111-8111-111111111111"
		if id == "a-sibling.json" {
			a.Metadata["account_uuid"] = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
			a.Metadata["organization_uuid"] = "22222222-2222-4222-8222-222222222222"
		}
		a.Metadata["account_id"] = "stable-" + id
		a.Metadata["refresh_token"] = "test-refresh-" + id
	}
	a = h.register(a)
	list := liveFirstList(t, a, models...)
	for _, model := range list.extra {
		model.MaxCompletionTokens = 1234
	}
	liveModelLists.put(a.ID, list)
	provimuxUpdateLearnedModels(provider)
	h.service.registerModelsForAuth(t.Context(), a)
	return a
}

func claudeDispatchBody(model string, stream bool, extra string) string {
	return fmt.Sprintf(`{"model":%q,"stream":%t,"messages":[{"role":"user","content":"question"}]%s}`, model, stream, extra)
}

func TestProvimuxClaudeLiveRetry(t *testing.T) {
	// date-safe: the dated Haiku ID is a known catalog model.
	for _, model := range []string{"claude-haiku-4-5-20251001", "claude-review-future"} {
		for _, mode := range []string{"json", "stream", "bootstrap"} {
			for _, change := range []string{"withdraw", "retain", "replace", "recreate"} {
				t.Run(model+"/"+mode+"/"+change, func(t *testing.T) {
					testClaudeLiveRetry(t, model, mode, change)
				})
			}
		}
	}
}

func testClaudeLiveRetry(t *testing.T, model, mode, change string) {
	h := liveDispatchHarness(t)
	s := h.service
	a := registerLiveDispatch(t, h, "claude", "main.json", "", model)
	var wrapper bootstrap401Executor
	if mode == "bootstrap" {
		base, ok := s.coreManager.Executor(a.Provider)
		if !ok {
			t.Fatal("missing Claude executor")
		}
		wrapper.ProviderExecutor = base
		s.coreManager.RegisterExecutor(&wrapper)
	}
	h.stand.observe = func(r *http.Request, body []byte, n int) {
		if strings.Contains(r.Header.Get("Authorization"), "rotated") != (n == 1) {
			t.Errorf("unexpected credential on attempt %d", n+1)
		}
		want := int64(64000) // Known Haiku keeps its catalog default across refresh.
		if model == "claude-review-future" {
			want = 1234
			if n == 1 {
				want = 6543
			}
		}
		if got := ojson.GetBytes(body, "max_tokens").Int(); got != want {
			t.Errorf("attempt %d max_tokens=%d, want %d", n+1, got, want)
		}
	}
	// Publish a concurrent credential refresh and replacement list before
	// the transport returns 401. Only a still-registered route may retry.
	h.stand.refusal = `{"type":"error","error":{"type":"authentication_error","message":"expired"}}`
	h.stand.status = func(_ *http.Request, n int) (int, http.Header) {
		if n != 0 {
			return 0, nil
		}
		updated := a.Clone()
		// The watcher supplies an unversioned update. A different login can
		// occupy the same file and keep its registration epoch and route.
		updated.Generation, updated.RegistrationEpoch = 0, 0
		updated.Metadata["access_token"] = "sk-ant-oat01-rotated-" + a.ID
		replaced := change == "replace" || change == "recreate"
		if replaced {
			updated.Metadata["account_id"] = "different-account"
			updated.Metadata["account_uuid"] = "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb"
			updated.Metadata["organization_uuid"] = "22222222-2222-4222-8222-222222222222"
			updated.Metadata["refresh_token"] = "different-refresh"
		}
		if change == "recreate" {
			s.coreManager.Remove(t.Context(), a.ID)
		}
		s.applyCoreAuthAddOrUpdate(t.Context(), updated)
		current, found := s.coreManager.GetByID(a.ID)
		if !found || current.Metadata["access_token"] != updated.Metadata["access_token"] ||
			(current.RegistrationEpoch != a.RegistrationEpoch) != (change == "recreate") {
			t.Error("credential update or epoch mismatch")
			return http.StatusBadRequest, nil
		}
		before, hadIdentity := coreauth.ProvimuxAccountIdentity(a)
		after, hasIdentity := coreauth.ProvimuxAccountIdentity(current)
		if !hadIdentity || !hasIdentity || (before != after) != replaced {
			t.Error("unexpected account identity after update")
		}
		next := model
		if change == "withdraw" {
			next = "claude-replacement"
		}
		list := liveFirstList(t, current, next)
		list.extra[0].MaxCompletionTokens = 6543
		liveModelLists.put(a.ID, list)
		provimuxUpdateLearnedModels(a.Provider)
		s.refreshModelRegistrationForAuth(current)
		if provimuxRegisteredModel(current, next) == nil || change == "withdraw" && provimuxRegisteredModel(current, model) != nil {
			t.Error("replacement list did not take effect")
		}
		return http.StatusUnauthorized, nil
	}
	answer := h.post("/v1/messages", claudeDispatchBody(model, mode != "json", ""), nil)
	if mode == "bootstrap" && !wrapper.delivered.Load() {
		t.Fatal("expected 401 on the first stream chunk")
	}
	attempts, status := 1, http.StatusConflict
	if change == "retain" {
		attempts, status = 2, http.StatusOK
	}
	if got := h.stand.all(); len(got) != attempts || answer.status != status {
		t.Fatalf("got HTTP %d after %+v, want HTTP %d after %d attempts", answer.status, got, status, attempts)
	}
}

func TestProvimuxClaudeLiveThinking(t *testing.T) {
	const model = "claude-review-future"
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			h := liveDispatchHarness(t)
			h.service.cfg.ForceModelPrefix = true
			a := registerLiveDispatch(t, h, "claude", "z-main.json", "team", model)
			list, err := parseClaudeLiveModelList([]byte(`{"data":[{"id":"`+model+`","max_tokens":1234,"capabilities":{"effort":{"low":{"supported":true},"high":{"supported":true}},"thinking":{"types":{"adaptive":{"supported":true}}}}}]}`), liveModelListNow())
			if err != nil {
				t.Fatal(err)
			}
			list.identity = liveModelListIdentity(a)
			liveModelLists.put(a.ID, list)
			provimuxUpdateLearnedModels(a.Provider)
			h.service.registerModelsForAuth(t.Context(), a)
			b := registerLiveDispatch(t, h, "claude", "a-sibling.json", "", model)
			if row := provimuxRegisteredModel(b, model); row == nil || row.Thinking != nil {
				t.Fatal("expected a bare sibling route without thinking")
			}
			h.stand.observe = func(r *http.Request, body []byte, n int) {
				if !strings.Contains(r.Header.Get("Authorization"), a.ID) || ojson.GetBytes(body, "model").String() != model ||
					ojson.GetBytes(body, "thinking.type").String() != "adaptive" || ojson.GetBytes(body, "output_config.effort").String() != "high" {
					t.Errorf("selected Claude route lost adaptive high thinking: %s", body)
				}
			}
			body := claudeDispatchBody("team/"+model, stream, `,"max_tokens":1234,"thinking":{"type":"adaptive"},"output_config":{"effort":"high"}`)
			if answer := h.post("/v1/messages", body, nil); answer.status != http.StatusOK || len(h.stand.all()) != 1 {
				t.Fatalf("got HTTP %d, attempts %+v", answer.status, h.stand.all())
			}
		})
	}
}

func TestProvimuxLiveModelCooldown(t *testing.T) {
	for _, provider := range []string{"claude", "gemini"} {
		for _, status := range []int{429, 503} {
			for _, stream := range []bool{false, true} {
				t.Run(fmt.Sprintf("%s/%d/stream=%t", provider, status, stream), func(t *testing.T) {
					testLiveModelCooldown(t, provider, status, stream)
				})
			}
		}
	}
}

func testLiveModelCooldown(t *testing.T, provider string, status int, stream bool) {
	h := liveDispatchHarness(t)
	h.service.cfg.ForceModelPrefix = true
	first, second := provider+"-first", provider+"-second"
	a := registerLiveDispatch(t, h, provider, "main.json", "team", first, second)
	send := func(model string) sentAnswer {
		if provider == "claude" {
			return h.post("/v1/messages", claudeDispatchBody("team/"+model, stream, ""), nil)
		}
		return h.post("/v1/chat/completions", chatBody("team/"+model, stream, ""), nil)
	}
	h.stand.refusal = fmt.Sprintf(`{"error":{"code":%d,"message":"temporary failure"}}`, status)
	h.stand.status = func(*http.Request, int) (int, http.Header) {
		return status, http.Header{"Retry-After": {"60"}}
	}
	if answer := send(first); answer.status != status || len(h.stand.all()) != 1 {
		t.Fatalf("got HTTP %d, attempts %+v", answer.status, h.stand.all())
	}
	manager := h.service.coreManager
	current, found := manager.GetByID(a.ID)
	if !found || current.Status != coreauth.StatusError || current.ModelStates[first] == nil ||
		coreauth.IsAuthAvailableForModel(current, first, time.Now()) || !coreauth.IsAuthAvailableForModel(current, second, time.Now()) {
		t.Fatalf("expected a model-specific cooldown: status=%s state=%+v", current.Status, current.ModelStates[first])
	}
	check := func(model string) {
		t.Helper()
		h.stand.reset()
		answer := send(model)
		if got := h.stand.all(); answer.status != http.StatusOK || len(got) != 1 || got[0].Model != model {
			t.Fatalf("expected one successful %s send, got HTTP %d, attempts %+v", model, answer.status, got)
		}
	}
	check(second)
	current, _ = manager.GetByID(a.ID)
	state := current.ModelStates[first]
	expired := time.Now().Add(-time.Minute)
	state.NextRetryAfter, state.Quota.NextRecoverAt = expired, expired
	current.NextRetryAfter, current.Quota.NextRecoverAt = expired, expired
	if _, err := manager.Update(t.Context(), current); err != nil {
		t.Fatal(err)
	}
	check(first)
}

func TestProvimuxLiveBeforeBind(t *testing.T) {
	for _, provider := range []string{"claude", "gemini"} {
		for _, change := range []string{"withdraw", "retain"} {
			t.Run(provider+"/"+change, func(t *testing.T) {
				h := liveDispatchHarness(t)
				model := provider + "-future"
				a := registerLiveDispatch(t, h, provider, "main.json", "", model)
				body := []byte(chatBody(model, false, ""))
				opts := executor.Options{SourceFormat: translator.FormatOpenAI, OriginalRequest: body, Metadata: map[string]any{}}
				intercepted := false
				opts.RequestAfterAuthInterceptor = func(context.Context, executor.RequestAfterAuthInterceptRequest) executor.RequestAfterAuthInterceptResponse {
					intercepted = true
					if change == "withdraw" {
						liveModelLists.put(a.ID, liveFirstList(t, a, provider+"-replacement"))
						provimuxUpdateLearnedModels(provider)
						h.service.refreshModelRegistrationForAuth(a)
					}
					return executor.RequestAfterAuthInterceptResponse{}
				}
				_, err := h.service.coreManager.Execute(t.Context(), []string{provider}, executor.Request{Model: model, Payload: body}, opts)
				if !intercepted {
					t.Fatal("selection interceptor not reached")
				}
				got := h.stand.all()
				if change == "withdraw" {
					if err == nil || !strings.Contains(err.Error(), "model_unavailable") || len(got) != 0 {
						t.Fatalf("withdrawn route sent %+v, error %v", got, err)
					}
				} else if err != nil || len(got) != 1 || got[0].Model != model {
					t.Fatalf("retained route sent %+v, error %v", got, err)
				}
			})
		}
	}
}

func TestProvimuxClaudeLiveOverloadWithdrawal(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			h := liveDispatchHarness(t)
			const model = "claude-future"
			a := registerLiveDispatch(t, h, "claude", "main.json", "", model)
			t.Cleanup(coreauth.ProvimuxSetRetryClockForTest(func(ctx context.Context, _ time.Duration) error {
				liveModelLists.put(a.ID, liveFirstList(t, a, "claude-replacement"))
				provimuxUpdateLearnedModels(a.Provider)
				h.service.refreshModelRegistrationForAuth(a)
				return ctx.Err()
			}, nil))
			h.stand.refusal = `{"type":"error","error":{"type":"overloaded_error","message":"Overloaded"}}`
			h.stand.status = func(*http.Request, int) (int, http.Header) { return 529, nil }
			answer := h.post("/v1/messages", claudeDispatchBody(model, stream, ""), nil)
			if got := h.stand.all(); answer.status != http.StatusConflict || len(got) != 1 {
				t.Fatalf("got HTTP %d after %+v, want 409 after one send", answer.status, got)
			}
		})
	}
}
