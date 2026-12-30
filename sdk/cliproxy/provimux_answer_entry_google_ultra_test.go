package cliproxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// Provimux: a Google AI Ultra login on the wire (answered-by.md 4; prices-and-cache.md 6.1). Its executor sends every
// request to the Gemini API's per-user quota Interactions endpoint, signed with the login's token; the answer names
// google-ai-ultra/<the model sent> there and nothing on another host or for another kind, the entry expected before
// the answer is the same one, and the usage Savings is handed keeps the cached tokens inside the input and the thought
// tokens beside the output. Every login, token and id is invented; nothing leaves the process.

// ultraSeen is one request the stand-in received, with what the Ultra executor sets on it.
type ultraSeen struct {
	path, authorization, apiClient, userAgent, apiKey, revision string
	store                                                       ojson.Result
	body                                                        []byte
}

// ultraWire records the headers of every request on top of the harness's stand-in, and the usage each answer settled.
type ultraWire struct {
	mu      sync.Mutex
	seen    []ultraSeen
	settled []cliproxyexecutor.ProvimuxSettledUsage
}

func (w *ultraWire) reset() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen, w.settled = nil, nil
}

func (w *ultraWire) last() (ultraSeen, []cliproxyexecutor.ProvimuxSettledUsage) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.seen) == 0 {
		return ultraSeen{}, append([]cliproxyexecutor.ProvimuxSettledUsage(nil), w.settled...)
	}
	return w.seen[len(w.seen)-1], append([]cliproxyexecutor.ProvimuxSettledUsage(nil), w.settled...)
}

// newUltraHarness is the sent harness with the invented Ultra client in force, a held catalog that has
// google-ai-ultra/gemini-4-hydrogen as providers.dev lists it (a subscription's included use), and the recorder.
func newUltraHarness(t *testing.T) (*sentHarness, *ultraWire) {
	t.Helper()
	h := newSentHarness(t, "")
	useAnsweredBook(t, newSentClock())
	sentUltraClient(h)
	included := "included"
	reading := provimuxTestReading("google-ai-ultra", "gemini-4-hydrogen", nil, nil)
	reading.Price.Billing = readings.Table[*string]{{Value: &included}}
	catalog := provimuxBuildTestCatalog(t, readings.ProviderReadings{Provider: "google-ai-ultra", Readings: []readings.Reading{reading}})
	wire := &ultraWire{}
	h.service.coreManager.SetProvimuxUsageHooks(&coreauth.ProvimuxUsageHooks{
		Catalog: func() *readings.Catalog {
			if held, _ := h.service.ProvimuxReadings(); held != nil {
				return held
			}
			return catalog
		},
		BillingMode: executor.ClaudeAnswerBillingMode,
		Publish: func(_ context.Context, settled cliproxyexecutor.ProvimuxSettledUsage) {
			wire.mu.Lock()
			defer wire.mu.Unlock()
			wire.settled = append(wire.settled, settled)
		},
	})
	reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
		body, err := io.ReadAll(r.Body)
		if err != nil {
			return nil, err
		}
		_ = r.Body.Close()
		r.Body = io.NopCloser(bytes.NewReader(body))
		wire.mu.Lock()
		wire.seen = append(wire.seen, ultraSeen{path: r.URL.Path, authorization: r.Header.Get("Authorization"), apiClient: r.Header.Get("X-Goog-Api-Client"),
			userAgent: r.Header.Get("User-Agent"), apiKey: r.Header.Get("X-Goog-Api-Key"), revision: r.Header.Get("Api-Revision"),
			body: body, store: ojson.GetBytes(body, "store")})
		wire.mu.Unlock()
		return h.stand.RoundTrip(r)
	}))
	return h, wire
}

func ultraAccount(file string, attributes map[string]string, metadata map[string]any) *coreauth.Auth {
	attrs := map[string]string{"auth_kind": "oauth", "path": "/provimux-test/auths/" + file, "source": "/provimux-test/auths/" + file}
	for k, v := range attributes {
		attrs[k] = v
	}
	meta := map[string]any{"type": "google-ultra", "access_token": "provimux-test-ultra-token", "refresh_token": "provimux-test-ultra-refresh",
		"email": "ultra@provimux-test.invalid", "expired": sentFar()}
	for k, v := range metadata {
		meta[k] = v
	}
	return &coreauth.Auth{ID: file, FileName: file, Provider: "google-ultra", Status: coreauth.StatusActive, Attributes: attrs, Metadata: meta}
}

// ultraLogin uses the service's model registration unless the test supplies explicit models.
func ultraLogin(t *testing.T, h *sentHarness, file string, attributes map[string]string, metadata map[string]any, models ...string) *coreauth.Auth {
	t.Helper()
	account := h.register(ultraAccount(file, attributes, metadata), models...)
	if len(models) == 0 && !h.service.registerModelsForAuth(t.Context(), account) {
		t.Fatal("fixture: the login's catalog models")
	}
	return account
}

// The login on Google's host: the catalog's model as the client names it, with an effort and without, over chat
// completions, a chat stream and a Responses stream. The executor's own request reaches the per-user quota endpoint
// with the login's token and the configured client's attribution, and no key; the answer names the login's account
// and google-ai-ultra/<model sent>; the expected entry is that one; and the usage Savings settles is that entry's, with
// the cached tokens inside the input and the thought tokens beside the output.
func TestProvimuxGoogleUltraOnTheWire(t *testing.T) {
	h, wire := newUltraHarness(t)
	account := ultraLogin(t, h, "provimux-test-ultra-catalog.json", nil, nil)
	const model = "gemini-4-hydrogen"
	want := "google-ai-ultra/" + model
	for _, tc := range []struct{ name, path, body, asked string }{
		{"chat completions", "/v1/chat/completions", chatBody(model, false, ""), model},
		{"a chat stream", "/v1/chat/completions", chatBody(model, true, ""), model},
		{"a Responses stream, as Pi sends", "/v1/responses", `{"model":"` + model + `","stream":true,"input":"provimux-test question"}`, model},
		{"an effort in the name", "/v1/chat/completions", chatBody(model+"(high)", false, ""), model + "(high)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.t = t
			h.stand.reset()
			wire.reset()
			expected := h.service.coreManager.ProvimuxExpectedEntry(account, tc.asked)
			answer := h.post(tc.path, tc.body, nil)
			got := h.checkSent(answer, account, "generativelanguage.googleapis.com", want)
			if got.Model != model || got.Signer != "authorization" || got.Path != "/v1beta/interactions:createPerUserQuota" {
				t.Fatalf("fixture: the stand-in received %+v", got)
			}
			if expected != want {
				t.Fatalf("expected entry %q, the answer named %q", expected, want)
			}
			seen, settled := wire.last()
			if seen.authorization != "Bearer provimux-test-ultra-token" || seen.apiKey != "" || seen.apiClient != sentUltraClientVersion ||
				seen.userAgent != sentUltraClientVersion || seen.revision == "" || !seen.store.Exists() || seen.store.Bool() {
				t.Fatalf("the executor's request: %+v", seen)
			}
			ultraCheckSettled(t, settled, account, want)
		})
	}
	h.t = t
	// The answered record: the name asked, the login's account, the entry.
	items := coreauth.ProvimuxAnswered(coreauth.ProvimuxClientRef(sentClientKey), account.ID, account.ProvimuxAccountMarker(), model)
	waitAnswered(t, func() bool {
		items = coreauth.ProvimuxAnswered(coreauth.ProvimuxClientRef(sentClientKey), account.ID, account.ProvimuxAccountMarker(), model)
		return len(items) > 0
	})
	if items[0].Entry != want {
		t.Fatalf("the record of the login's answers: %+v", items)
	}
}

// ultraCheckSettled asserts the one confirmed usage the answer settled: the login's account, the entry, and the
// Interactions usage split as the Gemini rows are (01-recording.md, section 3).
func ultraCheckSettled(t *testing.T, settled []cliproxyexecutor.ProvimuxSettledUsage, account *coreauth.Auth, entry string) {
	t.Helper()
	var confirmed []cliproxyexecutor.ProvimuxSettledUsage
	for _, s := range settled {
		if s.Confirmed {
			confirmed = append(confirmed, s)
		}
	}
	if len(confirmed) != 1 {
		t.Fatalf("settled usage: %+v", settled)
	}
	s := confirmed[0]
	if string(s.Entry) != entry || s.Account != account.ProvimuxAccountMarker() {
		t.Fatalf("settled entry %q account %q, want %q %q", s.Entry, s.Account, entry, account.ProvimuxAccountMarker())
	}
	b := usage.EnsureTokenBreakdownForProvider(s.Record.Detail, s.Record.Provider, s.Record.ExecutorType).TokenBreakdown
	wantInput := usage.TokenInputBreakdown{TotalTokens: standInUltraInput, UncachedTokens: standInUltraInput - standInUltraCached, CacheReadTokens: standInUltraCached}
	wantOutput := usage.TokenOutputBreakdown{TotalTokens: standInUltraOutput + standInUltraThought, NonReasoningTokens: standInUltraOutput, ReasoningTokens: standInUltraThought}
	if !b.Valid() || b.Input != wantInput || b.Output != wantOutput || b.TotalTokens != standInUltraTotal || b.UnclassifiedTokens != 0 {
		t.Fatalf("the usage settled for %s: %+v", entry, b)
	}
}

// Where the login's request does not go to the Gemini API's own host over https on the default port, or the credential
// is not a login, the answer names no entry and none is expected; a base URL that names Google's host with the API
// version still does. The base URL is read where the executor reads it: the login's attribute, else its metadata.
func TestProvimuxGoogleUltraOtherHostsAndKinds(t *testing.T) {
	h, _ := newUltraHarness(t)
	for _, tc := range []struct {
		name       string
		attributes map[string]string
		metadata   map[string]any
		host       string
		entry      string
	}{
		{name: "a base URL on a relay", attributes: map[string]string{"base_url": "https://provimux-test-relay.invalid"}, host: "provimux-test-relay.invalid"},
		{name: "a base URL on a relay, in the login's metadata", metadata: map[string]any{"base_url": "https://provimux-test-relay.invalid/v1beta"}, host: "provimux-test-relay.invalid"},
		{name: "Google's host over http", attributes: map[string]string{"base_url": "http://generativelanguage.googleapis.com"}, host: "generativelanguage.googleapis.com"},
		{name: "Google's host on another port", metadata: map[string]any{"base_url": "https://generativelanguage.googleapis.com:8443"}, host: "generativelanguage.googleapis.com"},
		{name: "Vertex's host", attributes: map[string]string{"base_url": "https://aiplatform.googleapis.com"}, host: "aiplatform.googleapis.com"},
		{name: "a credential that is not a login", attributes: map[string]string{"auth_kind": "apikey"}, host: "generativelanguage.googleapis.com"},
		{name: "Google's host with the API version", attributes: map[string]string{"base_url": "https://generativelanguage.googleapis.com/v1beta/"},
			host: "generativelanguage.googleapis.com", entry: "google-ai-ultra/{sent}"},
		{name: "Google's host with the API version, in the login's metadata", metadata: map[string]any{"base_url": "https://generativelanguage.googleapis.com/v1beta"},
			host: "generativelanguage.googleapis.com", entry: "google-ai-ultra/{sent}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h.t = t
			h.stand.reset()
			model := "provimux-test-ultra-" + strings.NewReplacer(" ", "-", "'", "", ",", "").Replace(tc.name)
			file := model + ".json"
			account := ultraLogin(t, h, file, tc.attributes, tc.metadata, model)
			expected := h.service.coreManager.ProvimuxExpectedEntry(account, model)
			answer := h.post("/v1/chat/completions", chatBody(model, false, ""), nil)
			want := strings.ReplaceAll(tc.entry, "{sent}", model)
			got := h.checkSent(answer, account, tc.host, want)
			if got.Model != model || !strings.HasSuffix(got.Path, "/v1beta/interactions:createPerUserQuota") {
				t.Fatalf("fixture: the stand-in received %+v", got)
			}
			if expected != want {
				t.Fatalf("expected entry %q, want %q (the answer named %q)", expected, want, answer.get(logging.ProvimuxEntryHeader))
			}
		})
	}
}

func TestProvimuxGoogleUltraPublishedWire(t *testing.T) {
	const model, entry = "gemini-helium", "google-ai-ultra/gemini-helium"
	h, wire, pd := ultraDiscovery(t, ultraPlan(model))
	auth := ultraLogin(t, h, "ultra-wire.json", nil, nil)
	ultraRegistered(t, auth, model)
	manager := h.service.coreManager
	if manager.ProvimuxExpectedEntry(auth, model) != entry || manager.AuthSupportsKeeperPin(auth, "responses") || manager.AuthSupportsKeeperPin(auth, "messages") {
		t.Fatal("wrong expected entry or keeper eligibility")
	}
	for _, tc := range []struct{ path, fields string }{
		{"/v1/chat/completions", `"messages":[{"role":"user","content":"question"}],"reasoning_effort":%q`},
		{"/v1/responses", `"input":"question","reasoning":{"effort":%q}`},
		{"/v1beta/interactions", `"input":"question","generation_config":{"thinking_level":%q}`},
	} {
		for _, stream := range []bool{false, true} {
			for _, level := range []string{"minimal", "low", "medium", "high", "xhigh"} {
				h.stand.reset()
				wire.reset()
				body := fmt.Sprintf(`{"model":%q,"stream":%t,"service_tier":"priority",%s}`, model, stream, fmt.Sprintf(tc.fields, level))
				answer := h.post(tc.path, body, nil)
				got := h.checkSent(answer, auth, "generativelanguage.googleapis.com", entry)
				seen, settled := wire.last()
				if got.Model != model || got.Signer != "authorization" || got.Path != "/v1beta/interactions:createPerUserQuota" ||
					seen.authorization != "Bearer provimux-test-ultra-token" || seen.apiKey != "" || seen.apiClient != sentUltraClientVersion ||
					ojson.GetBytes(seen.body, "service_tier").Exists() || ojson.GetBytes(seen.body, "stream").Bool() != stream ||
					ojson.GetBytes(seen.body, "generation_config.thinking_level").String() != level {
					t.Fatalf("%s stream=%v effort=%s sent %+v %s", tc.path, stream, level, got, seen.body)
				}
				if stream && len(parseSSEFrames([]byte(answer.body))) == 0 || !stream && !ojson.ValidBytes([]byte(answer.body)) {
					t.Fatalf("unexpected answer %s stream=%v: %s", tc.path, stream, answer.body)
				}
				ultraCheckSettled(t, settled, auth, entry)
			}
		}
	}
	h.stand.reset()
	wire.reset()
	h.stand.status = func(*http.Request, int) (int, http.Header) { return http.StatusBadRequest, nil }
	answer := h.post("/v1/chat/completions", chatBody(model, false, ""), nil)
	if answer.status != http.StatusBadRequest || answer.get(logging.ProvimuxEntryHeader) != "" || len(pd.requestsSnapshot()) != 0 {
		t.Fatalf("unexpected failure or discovery fetch: %+v", answer)
	}
	// Confirmation records which attempt answered, independently of whether
	// the vendor supplied token counts.
	checkNoUsage := func(answered bool) {
		t.Helper()
		_, settled := wire.last()
		confirmed := false
		for _, s := range settled {
			confirmed = confirmed || s.Confirmed
			d := s.Record.Detail
			if d.TotalTokens != 0 || d.InputTokens != 0 || d.OutputTokens != 0 || d.CachedTokens != 0 || d.ReasoningTokens != 0 || d.TokenBreakdown.TotalTokens != 0 {
				t.Fatalf("fabricated token counts: %+v", d)
			}
		}
		if confirmed != answered {
			t.Fatalf("confirmed=%v for answered=%v", confirmed, answered)
		}
	}
	checkNoUsage(false)
	wire.reset()
	reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
		return reviewOK(r, `{"id":"int_no_usage","status":"completed","model":"gemini-helium","steps":[{"type":"model_output","content":[{"type":"text","text":"ok"}]}]}`, "application/json"), nil
	}))
	answer = h.post("/v1/chat/completions", chatBody(model, false, ""), nil)
	if answer.status != http.StatusOK {
		t.Fatalf("answer without usage: %+v", answer)
	}
	checkNoUsage(true)
}
