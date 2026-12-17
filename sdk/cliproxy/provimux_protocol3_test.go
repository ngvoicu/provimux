package cliproxy

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/google/uuid"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func proto3Do(t *testing.T, h *sentHarness, method, path, body, key string, extra http.Header) (int, http.Header, []byte) {
	t.Helper()
	var reader io.Reader
	if body != "" {
		reader = strings.NewReader(body)
	}
	req, err := http.NewRequest(method, h.server.URL+path, reader)
	if err != nil {
		t.Fatal(err)
	}
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	if body != "" {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, vals := range extra {
		req.Header[k] = append([]string(nil), vals...)
	}
	resp, err := h.server.Client().Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatal(err)
	}
	return resp.StatusCode, resp.Header, raw
}

type sseEventFrame struct {
	Event string
	Data  string
	Raw   string
}

func parseSSEFrames(raw []byte) []sseEventFrame {
	normalized := strings.ReplaceAll(string(raw), "\r\n", "\n")
	parts := strings.Split(normalized, "\n\n")
	var out []sseEventFrame
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" || strings.HasPrefix(trimmed, ":") {
			continue
		}
		var ev sseEventFrame
		ev.Raw = trimmed
		var dataLines []string
		for _, line := range strings.Split(trimmed, "\n") {
			if strings.HasPrefix(line, "event:") {
				ev.Event = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
			} else if strings.HasPrefix(line, "data:") {
				dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
			}
		}
		ev.Data = strings.Join(dataLines, "\n")
		out = append(out, ev)
	}
	return out
}

func assertNoLegacyProvimuxHeaders(t *testing.T, hdr http.Header) {
	t.Helper()
	for _, field := range logging.ProvimuxFieldNames() {
		if vals := hdr.Values(field.Header); len(vals) != 0 {
			t.Fatalf("negotiated HTTP response leaked superseded header %s: %v", field.Header, vals)
		}
	}
}

func TestProvimuxProtocol3NegotiationAndIngressStripping(t *testing.T) {
	h := newSentHarness(t, sentMatrixConfig)
	sentLogins(t, h)

	var seenMu sync.Mutex
	var upstreamHeaders []http.Header
	reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
		seenMu.Lock()
		upstreamHeaders = append(upstreamHeaders, r.Header.Clone())
		seenMu.Unlock()
		return h.stand.RoundTrip(r)
	}))

	// 1. Unauthenticated requests get 401 before protocol negotiation 406.
	for _, proto := range []string{"2", "3"} {
		st, _, _ := proto3Do(t, h, http.MethodGet, "/v1/models", "", "", http.Header{handlers.ProvimuxProtocolHeader: {proto}})
		if st != http.StatusUnauthorized {
			t.Fatalf("unauthenticated X-Provimux-Protocol=%q got %d, want 401", proto, st)
		}
	}

	// 2. Authenticated unsupported revisions get 406 across models, inference, and WS handshake.
	for name, vals := range map[string][]string{
		"revision-2":       {"2"},
		"revision-4":       {"4"},
		"empty-header":     {""},
		"comma-list":       {"3, 2"},
		"duplicate-header": {"3", "3"},
	} {
		t.Run("unsupported/"+name, func(t *testing.T) {
			st, _, b := proto3Do(t, h, http.MethodGet, "/v1/models", "", sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: vals})
			if st != http.StatusNotAcceptable {
				t.Fatalf("GET /v1/models (%s) = %d (%s), want 406", name, st, b)
			}
			st, _, b = proto3Do(t, h, http.MethodPost, "/v1/chat/completions", chatBody("provimux-test-claude-key", false, ""), sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: vals})
			if st != http.StatusNotAcceptable {
				t.Fatalf("POST /v1/chat/completions (%s) = %d (%s), want 406", name, st, b)
			}
		})
	}

	// Unsupported protocol on WebSocket handshake returns 406 before upgrade.
	_, wsResp, wsErr := websocket.DefaultDialer.Dial(
		"ws"+strings.TrimPrefix(h.server.URL, "http")+"/v1/responses",
		http.Header{
			"Authorization":                 {"Bearer " + sentClientKey},
			handlers.ProvimuxProtocolHeader: {"2"},
		},
	)
	if wsErr == nil || wsResp == nil || wsResp.StatusCode != http.StatusNotAcceptable {
		t.Fatalf("WS handshake X-Provimux-Protocol=2: err=%v resp=%v, want 406", wsErr, wsResp)
	}

	// 3. Model detail route rejects protocol 3 with 406.
	if st, _, b := proto3Do(t, h, http.MethodGet, "/v1/models/provimux-test-claude-key", "", sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}}); st != http.StatusNotAcceptable {
		t.Fatalf("GET /v1/models/<id> protocol 3 = %d (%s), want 406", st, b)
	}

	// 4. Negotiated GET /v1/models returns Cache-Control: private, no-store and valid ModelList.
	st, hdr, body := proto3Do(t, h, http.MethodGet, "/v1/models", "", sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
	if st != http.StatusOK {
		t.Fatalf("GET /v1/models protocol 3 = %d: %s", st, body)
	}
	if cc := hdr.Get("Cache-Control"); cc != "private, no-store" {
		t.Fatalf("Cache-Control = %q, want private, no-store", cc)
	}
	figuresValidate(t, figuresContractSchemas(t), "ModelList", body)

	// 5. X-Provimux-Protocol never leaks upstream on inference routes.
	seenMu.Lock()
	upstreamHeaders = nil
	seenMu.Unlock()
	for _, tc := range []struct{ path, body string }{
		{"/v1/messages", `{"model":"provimux-test-claude-key","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`},
		{"/v1/chat/completions", chatBody("provimux-test-claude-key", false, "")},
		{"/v1/responses", `{"model":"provimux-test-codex-key","input":"hi"}`},
	} {
		st, _, raw := proto3Do(t, h, http.MethodPost, tc.path, tc.body, sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
		if st != http.StatusOK {
			t.Fatalf("POST %s protocol 3 = %d: %s", tc.path, st, raw)
		}
	}
	seenMu.Lock()
	defer seenMu.Unlock()
	if len(upstreamHeaders) != 3 {
		t.Fatalf("expected 3 upstream requests, got %d", len(upstreamHeaders))
	}
	for i, uh := range upstreamHeaders {
		for k := range uh {
			if strings.EqualFold(k, handlers.ProvimuxProtocolHeader) {
				t.Fatalf("upstream request %d leaked %s header: %v", i, k, uh[k])
			}
		}
	}

	// 6. Home mode rejects protocol-3 GET /v1/models with 406.
	homeCfg := h.service.currentConfig().CloneForRuntime()
	homeCfg.Home.Enabled = true
	h.service.coreManager.SetConfigSnapshot(homeCfg)
	t.Cleanup(func() { h.service.coreManager.SetConfigSnapshot(h.service.currentConfig()) })
	if st, _, b := proto3Do(t, h, http.MethodGet, "/v1/models", "", sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}}); st != http.StatusNotAcceptable {
		t.Fatalf("Home mode GET /v1/models protocol 3 = %d (%s), want 406", st, b)
	}
}

func TestProvimuxProtocol3ModelsForecastScopingAndBillingLifecycle(t *testing.T) {
	tokenA := "sk-ant-oat01-proto3-a-" + rand.Text()
	tokenB := "sk-ant-oat01-proto3-b-" + rand.Text()
	tokenA2 := "sk-ant-oat01-proto3-a-rot-" + rand.Text()
	h := newSentHarness(t, "")
	useAnsweredBook(t, newSentClock())
	far := sentFar()

	const sharedModel = "claude-fable-5-2"
	authA := h.register(&coreauth.Auth{
		ID: "proto3-claude-a.json", FileName: "proto3-claude-a.json", Provider: "claude", Status: coreauth.StatusActive,
		Attributes: map[string]string{"auth_kind": "oauth", "priority": "10", "path": "/provimux-test/auths/proto3-claude-a.json"},
		Metadata: map[string]any{
			"type": "claude", "access_token": tokenA, "expired": far,
			"organization_uuid": "11111111-1111-4111-8111-111111111111",
			"account_uuid":      "aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		},
	}, sharedModel)
	authB := h.register(&coreauth.Auth{
		ID: "proto3-claude-b.json", FileName: "proto3-claude-b.json", Provider: "claude", Status: coreauth.StatusActive,
		Attributes: map[string]string{"auth_kind": "oauth", "priority": "10", "cloak_cache_ttl": "5m", "path": "/provimux-test/auths/proto3-claude-b.json"},
		Metadata: map[string]any{
			"type": "claude", "access_token": tokenB, "expired": far,
			"organization_uuid": "22222222-2222-4222-8222-222222222222",
			"account_uuid":      "bbbbbbbb-bbbb-4bbb-8bbb-bbbbbbbbbbbb",
		},
	}, sharedModel)

	// Distinct route per credential so we can target A or B deterministically while BOTH also serve sharedModel.
	registry.GetGlobalRegistry().RegisterClient(authA.ID, "claude", []*registry.ModelInfo{
		{ID: sharedModel, Object: "model", OwnedBy: "anthropic"},
		{ID: "only-a", Object: "model", OwnedBy: "anthropic"},
	})
	registry.GetGlobalRegistry().RegisterClient(authB.ID, "claude", []*registry.ModelInfo{
		{ID: sharedModel, Object: "model", OwnedBy: "anthropic"},
		{ID: "only-b", Object: "model", OwnedBy: "anthropic"},
	})

	type forecastRow struct {
		Provider string  `json:"provider"`
		Kind     string  `json:"kind"`
		Priority int     `json:"priority"`
		Host     *string `json:"host"`
		Forecast *struct {
			GatewayProtocol int               `json:"gateway_protocol"`
			Account         string            `json:"account"`
			Model           string            `json:"model"`
			Answered        []string          `json:"answered"`
			Expected        *string           `json:"expected"`
			Adds            map[string]string `json:"adds"`
			BillingMode     *string           `json:"billing_mode"`
		} `json:"forecast"`
	}
	fetchRows := func(key, model string) []forecastRow {
		t.Helper()
		st, hdr, raw := proto3Do(t, h, http.MethodGet, "/v1/models", "", key, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
		if st != http.StatusOK {
			t.Fatalf("GET /v1/models = %d: %s", st, raw)
		}
		if hdr.Get("Cache-Control") != "private, no-store" {
			t.Fatalf("missing Cache-Control: %q", hdr.Get("Cache-Control"))
		}
		figuresValidate(t, figuresContractSchemas(t), "ModelList", raw)
		var doc struct {
			Data []struct {
				ID       string        `json:"id"`
				Accounts []forecastRow `json:"accounts"`
			} `json:"data"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatal(err)
		}
		for _, m := range doc.Data {
			if m.ID == model {
				return m.Accounts
			}
		}
		t.Fatalf("model %s missing from list: %s", model, raw)
		return nil
	}
	rowByMarker := func(rows []forecastRow, marker string) forecastRow {
		t.Helper()
		for _, r := range rows {
			if r.Forecast != nil && r.Forecast.Account == marker {
				return r
			}
		}
		t.Fatalf("marker %s not found in %+v", marker, rows)
		return forecastRow{}
	}

	markerA := authA.ProvimuxAccountMarker()
	markerB := authB.ProvimuxAccountMarker()

	// 1. Both candidates with identical expected ref stay two distinct candidates in stable tie order (ID ascending).
	// Before any answer, billing_mode MUST be null (never inferred from OAuth shape or 1h default).
	rows := fetchRows(sentClientKey, sharedModel)
	if len(rows) != 2 {
		t.Fatalf("expected 2 candidate rows for %s, got %d: %+v", sharedModel, len(rows), rows)
	}
	if rows[0].Forecast == nil || rows[1].Forecast == nil || rows[0].Forecast.Account != markerA || rows[1].Forecast.Account != markerB {
		t.Fatalf("unstable tie order: got [%v, %v], want [%s, %s]", rows[0].Forecast, rows[1].Forecast, markerA, markerB)
	}
	for i, r := range rows {
		if r.Forecast.Expected == nil || *r.Forecast.Expected != "claude-subscription/claude-fable-5-2" {
			t.Fatalf("row %d expected = %v", i, r.Forecast.Expected)
		}
		if r.Forecast.BillingMode != nil {
			t.Fatalf("row %d billing_mode = %q before any affirmative observation, want null", i, *r.Forecast.BillingMode)
		}
		if len(r.Forecast.Answered) != 0 {
			t.Fatalf("row %d answered = %v, want []", i, r.Forecast.Answered)
		}
	}
	if rows[0].Forecast.Adds["cache.retention"] != "1h" || rows[1].Forecast.Adds["cache.retention"] != "5m" {
		t.Fatalf("adds mismatch: A=%v B=%v", rows[0].Forecast.Adds, rows[1].Forecast.Adds)
	}

	var mu sync.Mutex
	var replyHeaders map[string]string
	var replyStatus int
	var blockOnToken string
	var blockedArrived, blockedRelease chan struct{}

	reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
		mu.Lock()
		hdrs := replyHeaders
		code := replyStatus
		blkTok := blockOnToken
		arr := blockedArrived
		rel := blockedRelease
		mu.Unlock()
		if blkTok != "" && strings.Contains(r.Header.Get("Authorization"), blkTok) {
			close(arr)
			<-rel
		}
		if code != 0 && code != http.StatusOK {
			hMap := http.Header{"Content-Type": {"application/json"}}
			for k, v := range hdrs {
				hMap.Set(k, v)
			}
			return &http.Response{
				StatusCode: code,
				Header:     hMap,
				Body:       io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"rate_limit_error","message":"limit"}}`)),
				Request:    r,
			}, nil
		}
		resp, err := h.stand.RoundTrip(r)
		if err == nil && resp != nil {
			for k, v := range hdrs {
				resp.Header.Set(k, v)
			}
		}
		return resp, err
	}))

	// 2. Affirmative included on A (for keyA) and affirmative usage_credits on B (for keyB).
	// Force B to answer sharedModel by pausing A briefly? Even simpler: call sharedModel while B has higher priority, then A!
	bHigh := authB.Clone()
	bHigh.Attributes["priority"] = "20"
	authB, _ = h.service.coreManager.Update(t.Context(), bHigh)

	mu.Lock()
	replyStatus = http.StatusOK
	replyHeaders = provimuxOnCreditsHeaders
	mu.Unlock()
	st, _, raw := proto3Do(t, h, http.MethodPost, "/v1/messages",
		`{"model":"`+sharedModel+`","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
		sentOtherClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
	if st != http.StatusOK {
		t.Fatalf("B turn failed: %d %s", st, raw)
	}

	// Now raise A above B so A answers sharedModel for keyA with included headers.
	aHigh := authA.Clone()
	aHigh.Attributes["priority"] = "30"
	authA, _ = h.service.coreManager.Update(t.Context(), aHigh)

	mu.Lock()
	replyStatus = http.StatusOK
	replyHeaders = provimuxWithinPlanHeaders
	mu.Unlock()
	st, _, raw = proto3Do(t, h, http.MethodPost, "/v1/messages",
		`{"model":"`+sharedModel+`","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
		sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
	if st != http.StatusOK {
		t.Fatalf("A turn failed: %d %s", st, raw)
	}

	// Verify priority order [A (30), B (20)], billing modes (A=included, B=usage_credits), and strict caller-key scoping of answered[].
	rowsKeyA := fetchRows(sentClientKey, sharedModel)
	rowsKeyB := fetchRows(sentOtherClientKey, sharedModel)
	if rowsKeyA[0].Forecast.Account != markerA || rowsKeyA[1].Forecast.Account != markerB {
		t.Fatalf("priority order mismatch: %+v", rowsKeyA)
	}
	if rowsKeyA[0].Forecast.BillingMode == nil || *rowsKeyA[0].Forecast.BillingMode != "included" {
		t.Fatalf("A billing_mode = %v, want included", rowsKeyA[0].Forecast.BillingMode)
	}
	if rowsKeyA[1].Forecast.BillingMode == nil || *rowsKeyA[1].Forecast.BillingMode != "usage_credits" {
		t.Fatalf("B billing_mode = %v, want usage_credits", rowsKeyA[1].Forecast.BillingMode)
	}
	if len(rowsKeyA[0].Forecast.Answered) != 1 || rowsKeyA[0].Forecast.Answered[0] != "claude-subscription/claude-fable-5-2" || len(rowsKeyA[1].Forecast.Answered) != 0 {
		t.Fatalf("keyA answered scoping wrong: A=%v B=%v", rowsKeyA[0].Forecast.Answered, rowsKeyA[1].Forecast.Answered)
	}
	if len(rowsKeyB[0].Forecast.Answered) != 0 || len(rowsKeyB[1].Forecast.Answered) != 1 || rowsKeyB[1].Forecast.Answered[0] != "claude-subscription/claude-fable-5-2" {
		t.Fatalf("keyB answered scoping wrong: A=%v B=%v", rowsKeyB[0].Forecast.Answered, rowsKeyB[1].Forecast.Answered)
	}

	// 3. Failed attempt (HTTP 400, non-cooldown error) on A with credits headers MUST NOT update A's forecast billing_mode.
	mu.Lock()
	replyStatus = http.StatusBadRequest
	replyHeaders = provimuxOnCreditsHeaders
	mu.Unlock()
	st, _, _ = proto3Do(t, h, http.MethodPost, "/v1/messages",
		`{"model":"only-a","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`,
		sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
	if st == http.StatusOK {
		t.Fatal("expected failed attempt")
	}
	if bm := rowByMarker(fetchRows(sentClientKey, sharedModel), markerA).Forecast.BillingMode; bm == nil || *bm != "included" {
		t.Fatalf("failed attempt altered A billing_mode to %v", bm)
	}

	// 4. Stale-generation in-flight update: start a turn on A with tokenA, rotate A to tokenA2 while in flight,
	// then let the old turn complete with affirmative usage_credits headers. The rotated generation MUST stay null!
	arrived, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	doRelease := func() { releaseOnce.Do(func() { close(release) }) }
	t.Cleanup(doRelease)
	mu.Lock()
	replyStatus = http.StatusOK
	replyHeaders = provimuxOnCreditsHeaders
	blockOnToken = tokenA
	blockedArrived = arrived
	blockedRelease = release
	mu.Unlock()

	inflightDone := make(chan int, 1)
	go func() {
		code, _, _ := proto3Do(t, h, http.MethodPost, "/v1/messages",
			`{"model":"`+sharedModel+`","max_tokens":16,"messages":[{"role":"user","content":"stale-gen"}]}`,
			sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
		inflightDone <- code
	}()
	select {
	case <-arrived:
	case <-time.After(5 * time.Second):
		doRelease()
		<-inflightDone
		t.Fatal("in-flight request never reached stand-in")
	}

	// Rotate A's bearer token while the old generation is in flight.
	rotated := authA.Clone()
	rotated.Metadata["access_token"] = tokenA2
	authA, _ = h.service.coreManager.Update(t.Context(), rotated)

	// Immediately after rotation, A's billing_mode is invalidated (null).
	if bm := rowByMarker(fetchRows(sentClientKey, sharedModel), markerA).Forecast.BillingMode; bm != nil {
		doRelease()
		<-inflightDone
		t.Fatalf("bearer rotation did not invalidate billing_mode: got %q", *bm)
	}

	// Complete the stale-generation turn.
	doRelease()
	if code := <-inflightDone; code != http.StatusOK {
		t.Fatalf("in-flight turn status = %d", code)
	}
	mu.Lock()
	blockOnToken = ""
	mu.Unlock()

	// Stale generation update MUST be dropped: rotated A still has billing_mode: null!
	if bm := rowByMarker(fetchRows(sentClientKey, sharedModel), markerA).Forecast.BillingMode; bm != nil {
		t.Fatalf("stale-generation in-flight response overwrote rotated billing_mode to %q", *bm)
	}

	// 5. Undisclosed marker (models.answered-by: false): BOTH candidate rows stay present with forecast: null (never drop routes!).
	was := logging.SetProvimuxAnsweredBy(false)
	undisclosed := fetchRows(sentClientKey, sharedModel)
	logging.SetProvimuxAnsweredBy(was)
	if len(undisclosed) != 2 {
		t.Fatalf("models.answered-by:false dropped routes: got %d, want 2", len(undisclosed))
	}
	for i, r := range undisclosed {
		if r.Forecast != nil {
			t.Fatalf("models.answered-by:false row %d leaked forecast: %+v", i, r.Forecast)
		}
	}

	// 6. Removing credential B purges its cached billing_mode; re-registering starts fresh with billing_mode: null.
	if bm := h.service.coreManager.ProvimuxBillingMode(authB, sharedModel); bm == nil || *bm != "usage_credits" {
		t.Fatalf("fixture: B billing_mode before removal = %v", bm)
	}
	if !h.service.coreManager.RemoveIf(t.Context(), authB.ID, func(*coreauth.Auth) bool { return true }) {
		t.Fatal("fixture: failed to remove authB")
	}
	if bm := h.service.coreManager.ProvimuxBillingMode(authB, sharedModel); bm != nil {
		t.Fatalf("removed credential still returned billing_mode %q", *bm)
	}
}

func TestProvimuxProtocol3ClaudeReceiptsJSONAndSSE(t *testing.T) {
	token := "sk-ant-oat01-proto3-receipt-" + rand.Text()
	h := newSentHarness(t, `api-keys:
  claude:
    - name: provimux-test-claude-uncloaked
      models:
        - name: claude-fable-5-2
          alias: uncloaked-claude
      keys:
        - api-key: sk-ant-api03-proto3-uncloaked
`)
	useAnsweredBook(t, newSentClock())
	login := h.register(&coreauth.Auth{
		ID: "proto3-claude-receipt.json", FileName: "proto3-claude-receipt.json", Provider: "claude", Status: coreauth.StatusActive,
		Attributes: map[string]string{"auth_kind": "oauth", "cloak_cache_ttl": "5m", "path": "/provimux-test/auths/proto3-claude-receipt.json"},
		Metadata: map[string]any{
			"type": "claude", "access_token": token, "expired": sentFar(),
			"organization_uuid": "33333333-3333-4333-8333-333333333333",
			"account_uuid":      "cccccccc-cccc-4ccc-8ccc-cccccccccccc",
		},
	}, "claude-fable-5-2")
	uncloaked := sentKeyFor(t, h, "uncloaked-claude").Clone()
	uncloaked.Attributes["cloak_mode"] = "never"
	uncloaked, _ = h.service.coreManager.Update(t.Context(), uncloaked)

	schemas := figuresContractSchemas(t)

	type usageScenario struct {
		name           string
		model          string
		account        *coreauth.Auth
		wantEntry      string
		reqHeaders     http.Header
		reqExtra       string
		usageJSON      string
		deltaUsageJSON string
		respHeaders    map[string]string
		wantBilling    any
		wantBlockTTLs  []string // nil means expect JSON null, []string{} means expect []
		wantWrite5m    *int64
		wantWrite1h    *int64
		wantWriteNull  bool
	}
	i64 := func(v int64) *int64 { return &v }
	cases := []usageScenario{
		{
			name:          "root-5m-unsplit-100000-included",
			model:         "claude-fable-5-2",
			account:       login,
			wantEntry:     "claude-subscription/claude-fable-5-2",
			reqExtra:      `"cache_control":{"type":"ephemeral"},`,
			usageJSON:     `{"input_tokens":10,"output_tokens":5,"cache_creation_input_tokens":100000}`,
			respHeaders:   provimuxWithinPlanHeaders,
			wantBilling:   "included",
			wantBlockTTLs: []string{"5m"},
			wantWrite5m:   i64(100000),
			wantWrite1h:   i64(0),
		},
		{
			name:          "omitted-cache-creation-total",
			model:         "claude-fable-5-2",
			account:       login,
			wantEntry:     "claude-subscription/claude-fable-5-2",
			reqExtra:      `"cache_control":{"type":"ephemeral"},`,
			usageJSON:     `{"input_tokens":10,"output_tokens":5}`,
			respHeaders:   provimuxWithinPlanHeaders,
			wantBilling:   "included",
			wantBlockTTLs: []string{"5m"},
			wantWriteNull: true,
		},
		{
			name:          "explicit-zero-cache-creation-usage-credits",
			model:         "claude-fable-5-2",
			account:       login,
			wantEntry:     "claude-subscription/claude-fable-5-2",
			reqExtra:      `"cache_control":{"type":"ephemeral"},`,
			usageJSON:     `{"input_tokens":10,"output_tokens":5,"cache_creation_input_tokens":0}`,
			respHeaders:   map[string]string{"Anthropic-Ratelimit-Unified-Status": "rejected", "Anthropic-Ratelimit-Unified-Overage-Status": "allowed_warning"},
			wantBilling:   "usage_credits",
			wantBlockTTLs: []string{"5m"},
			wantWrite5m:   i64(0),
			wantWrite1h:   i64(0),
		},
		{
			name:          "mixed-5m-1h-unsplit-rejected-overage",
			model:         "uncloaked-claude",
			account:       uncloaked,
			wantEntry:     "anthropic/claude-fable-5-2",
			reqExtra:      `"system":[{"type":"text","text":"sys","cache_control":{"type":"ephemeral","ttl":"1h"}}],"cache_control":{"type":"ephemeral","ttl":"5m"},`,
			usageJSON:     `{"input_tokens":10,"output_tokens":5,"cache_creation_input_tokens":5000}`,
			respHeaders:   map[string]string{"Anthropic-Ratelimit-Unified-Status": "rejected", "Anthropic-Ratelimit-Unified-Overage-Status": "rejected"},
			wantBilling:   nil,
			wantBlockTTLs: []string{"5m", "1h"},
			wantWriteNull: true,
		},
		{
			name:          "observable-absence-empty-block-ttls",
			model:         "uncloaked-claude",
			account:       uncloaked,
			wantEntry:     "anthropic/claude-fable-5-2",
			reqExtra:      `"prompt_cache_options":{"mode":"explicit"},"max_tokens":16,`,
			usageJSON:     `{"input_tokens":10,"output_tokens":1}`,
			respHeaders:   nil,
			wantBilling:   nil,
			wantBlockTTLs: []string{},
			wantWriteNull: true,
		},
	}

	for _, tc := range cases {
		for _, stream := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/stream=%v", tc.name, stream), func(t *testing.T) {
				reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
					if r.Body != nil {
						_, _ = io.ReadAll(r.Body)
						_ = r.Body.Close()
					}
					hdr := http.Header{
						"X-Provimux-Request-Id": {"upstream-spoof-req-id"},
					}
					for k, v := range tc.respHeaders {
						hdr.Set(k, v)
					}
					if !stream {
						hdr.Set("Content-Type", "application/json")
						// Include a spoofed provimux_answered_attempt from upstream to prove gateway replaces it.
						payload := fmt.Sprintf(`{"id":"msg_p3","type":"message","role":"assistant","model":"claude-fable-5-2","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","stop_sequence":null,"usage":%s,"provimux_answered_attempt":{"gateway_protocol":3,"request_id":"spoof","attempt_id":"spoof","account":"a.aaaaaaaaaaaaaaaaaaaa","entry":null,"api":null,"billing_mode":null,"block_ttls":null,"write_tokens":null}}`, tc.usageJSON)
						return &http.Response{StatusCode: http.StatusOK, Header: hdr, Body: io.NopCloser(strings.NewReader(payload)), Request: r}, nil
					}
					hdr.Set("Content-Type", "text/event-stream")
					sse := "event: message_start\ndata: " + fmt.Sprintf(`{"type":"message_start","message":{"id":"msg_p3","type":"message","role":"assistant","model":"claude-fable-5-2","content":[],"stop_reason":null,"usage":%s}}`, tc.usageJSON) + "\n\n" +
						"event: provimux.answered_attempt\ndata: " + `{"gateway_protocol":3,"request_id":"spoof","attempt_id":"spoof","account":"a.aaaaaaaaaaaaaaaaaaaa","entry":null,"api":null,"billing_mode":null,"block_ttls":null,"write_tokens":null}` + "\n\n" +
						"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n" +
						"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"ok\"}}\n\n" +
						"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n" +
						"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":5}}\n\n" +
						"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
					return &http.Response{StatusCode: http.StatusOK, Header: hdr, Body: io.NopCloser(strings.NewReader(sse)), Request: r}, nil
				}))

				maxTokensField := `"max_tokens":32,`
				if strings.Contains(tc.reqExtra, `"max_tokens":`) {
					maxTokensField = ""
				}
				body := fmt.Sprintf(`{"model":%q,"stream":%t,%s%s"messages":[{"role":"user","content":"hello"}]}`, tc.model, stream, maxTokensField, tc.reqExtra)
				reqHdr := http.Header{handlers.ProvimuxProtocolHeader: {"3"}}
				for k, v := range tc.reqHeaders {
					reqHdr[k] = append([]string(nil), v...)
				}
				st, respHdr, raw := proto3Do(t, h, http.MethodPost, "/v1/messages", body, sentClientKey, reqHdr)
				if st != http.StatusOK {
					t.Fatalf("HTTP %d: %s", st, raw)
				}
				assertNoLegacyProvimuxHeaders(t, respHdr)
				reqID := respHdr.Get(handlers.ProvimuxRequestIDHeader)
				if _, err := uuid.Parse(reqID); err != nil || reqID == "upstream-spoof-req-id" {
					t.Fatalf("X-Provimux-Request-Id = %q, want valid server UUID", reqID)
				}

				var receiptRaw []byte
				if !stream {
					r := ojson.GetBytes(raw, handlers.ProvimuxAnsweredAttemptField)
					if !r.Exists() {
						t.Fatalf("missing %s on JSON response: %s", handlers.ProvimuxAnsweredAttemptField, raw)
					}
					receiptRaw = []byte(r.Raw)
				} else {
					frames := parseSSEFrames(raw)
					var receiptIdxs []int
					stopIdx := -1
					for i, f := range frames {
						if f.Event == handlers.ProvimuxAnsweredAttemptEvent {
							receiptIdxs = append(receiptIdxs, i)
						}
						if f.Event == "message_stop" {
							stopIdx = i
						}
					}
					if len(receiptIdxs) != 1 || stopIdx < 0 || receiptIdxs[0] != stopIdx-1 {
						t.Fatalf("SSE framing wrong: receiptIdxs=%v stopIdx=%d frames=%+v", receiptIdxs, stopIdx, frames)
					}
					receiptRaw = []byte(frames[receiptIdxs[0]].Data)
				}

				figuresValidate(t, schemas, "AnsweredAttempt", receiptRaw)

				var got struct {
					GatewayProtocol int       `json:"gateway_protocol"`
					RequestID       string    `json:"request_id"`
					AttemptID       string    `json:"attempt_id"`
					Account         string    `json:"account"`
					Entry           *string   `json:"entry"`
					API             *string   `json:"api"`
					BillingMode     *string   `json:"billing_mode"`
					BlockTTLs       *[]string `json:"block_ttls"`
					WriteTokens     *struct {
						Five *int64 `json:"5m"`
						Hour *int64 `json:"1h"`
					} `json:"write_tokens"`
				}
				if err := json.Unmarshal(receiptRaw, &got); err != nil {
					t.Fatalf("unmarshal receipt: %v: %s", err, receiptRaw)
				}
				if got.GatewayProtocol != 3 || got.RequestID != reqID {
					t.Fatalf("protocol=%d request_id=%q want 3/%q", got.GatewayProtocol, got.RequestID, reqID)
				}
				if _, err := uuid.Parse(got.AttemptID); err != nil {
					t.Fatalf("attempt_id %q is not a UUID", got.AttemptID)
				}
				if got.Account != tc.account.ProvimuxAccountMarker() {
					t.Fatalf("account = %q, want %q", got.Account, tc.account.ProvimuxAccountMarker())
				}
				if got.Entry == nil || *got.Entry != tc.wantEntry {
					t.Fatalf("entry = %v, want %q", got.Entry, tc.wantEntry)
				}
				if got.API == nil || *got.API != "messages" {
					t.Fatalf("api = %v, want messages", got.API)
				}
				if tc.wantBilling == nil {
					if got.BillingMode != nil {
						t.Fatalf("billing_mode = %q, want null", *got.BillingMode)
					}
				} else if got.BillingMode == nil || *got.BillingMode != tc.wantBilling.(string) {
					t.Fatalf("billing_mode = %v, want %v", got.BillingMode, tc.wantBilling)
				}
				if got.BlockTTLs == nil {
					t.Fatalf("block_ttls = null, want %v", tc.wantBlockTTLs)
				}
				// Cloaked login may add breakpoints; check expected markers appear in order for uncloaked,
				// or check every reported TTL is 5m for cloaked 5m case.
				if tc.account == uncloaked {
					if strings.Join(*got.BlockTTLs, ",") != strings.Join(tc.wantBlockTTLs, ",") {
						t.Fatalf("block_ttls = %v, want %v", *got.BlockTTLs, tc.wantBlockTTLs)
					}
				} else {
					if len(*got.BlockTTLs) == 0 {
						t.Fatalf("cloaked block_ttls empty: %s", receiptRaw)
					}
					for _, ttl := range *got.BlockTTLs {
						if ttl != "5m" {
							t.Fatalf("cloaked 5m block_ttls = %v, expected only 5m", *got.BlockTTLs)
						}
					}
				}
				if tc.wantWriteNull {
					if got.WriteTokens != nil {
						t.Fatalf("write_tokens = %+v, want null", got.WriteTokens)
					}
				} else {
					if got.WriteTokens == nil || got.WriteTokens.Five == nil || got.WriteTokens.Hour == nil ||
						*got.WriteTokens.Five != *tc.wantWrite5m || *got.WriteTokens.Hour != *tc.wantWrite1h {
						t.Fatalf("write_tokens = %+v, want 5m=%d 1h=%d (%s)", got.WriteTokens, *tc.wantWrite5m, *tc.wantWrite1h, receiptRaw)
					}
				}
			})
		}
	}

	// Guarded keeper route POST /v1/provimux/keeper/messages also emits protocol-3 receipts on JSON and SSE.
	t.Run("keeper-messages", func(t *testing.T) {
		affinity := coreauth.NewSessionAffinitySelectorWithConfig(coreauth.SessionAffinityConfig{
			Fallback: &coreauth.FillFirstSelector{}, TTL: time.Hour, RebindOn: coreauth.SessionAffinityRebindOnQuota,
		})
		t.Cleanup(affinity.Stop)
		h.service.coreManager.SetSelector(affinity)
		cfg := h.service.currentConfig().CloneForRuntime()
		cfg.Routing.SessionAffinity = true
		h.service.server.UpdateClients(cfg)

		for _, stream := range []bool{false, true} {
			reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
				var reqBody []byte
				if r.Body != nil {
					reqBody, _ = io.ReadAll(r.Body)
					_ = r.Body.Close()
				}
				isStream := ojson.GetBytes(reqBody, "stream").Bool()
				hdr := http.Header{}
				for k, v := range provimuxWithinPlanHeaders {
					hdr.Set(k, v)
				}
				if !isStream {
					hdr.Set("Content-Type", "application/json")
					return &http.Response{
						StatusCode: http.StatusOK, Header: hdr, Request: r,
						Body: io.NopCloser(strings.NewReader(`{"id":"msg_kp","type":"message","role":"assistant","model":"claude-fable-5-2","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":5,"output_tokens":2,"cache_creation_input_tokens":1000}}`)),
					}, nil
				}
				hdr.Set("Content-Type", "text/event-stream")
				sse := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_kp\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"claude-fable-5-2\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":5,\"output_tokens\":0,\"cache_creation_input_tokens\":1000}}}\n\n" +
					"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"end_turn\",\"stop_sequence\":null},\"usage\":{\"output_tokens\":2}}\n\n" +
					"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n"
				return &http.Response{StatusCode: http.StatusOK, Header: hdr, Request: r, Body: io.NopCloser(strings.NewReader(sse))}, nil
			}))

			sessionID := "keeper-proto3-sess-" + fmt.Sprint(stream)
			sessionHdr := http.Header{
				"X-Session-Affinity":       {sessionID},
				"X-Claude-Code-Session-Id": {sessionID},
			}
			// Establish session affinity via an ordinary turn first so keeperpin admits the guarded request.
			firstBody := fmt.Sprintf(`{"model":"claude-fable-5-2","max_tokens":16,"messages":[{"role":"user","content":[{"type":"text","text":"seed","cache_control":{"type":"ephemeral","ttl":"5m"}}]}]}`)
			if st, _, raw := proto3Do(t, h, http.MethodPost, "/v1/messages", firstBody, sentClientKey, sessionHdr); st != http.StatusOK {
				t.Fatalf("seed turn %d: %s", st, raw)
			}
			// Now issue the guarded keeper request with X-Provimux-Protocol: 3.
			keeperHdr := sessionHdr.Clone()
			keeperHdr.Set(handlers.ProvimuxProtocolHeader, "3")
			keeperHdr.Set(keeperpin.Header, fmt.Sprintf(`%s; entry="claude-subscription/claude-fable-5-2"; cache="5m"`, login.ProvimuxAccountMarker()))
			keeperBody := fmt.Sprintf(`{"model":"claude-fable-5-2","stream":%t,"max_tokens":16,"messages":[{"role":"user","content":[{"type":"text","text":"keep","cache_control":{"type":"ephemeral","ttl":"5m"}}]}]}`, stream)
			st, respHdr, raw := proto3Do(t, h, http.MethodPost, keeperpin.MessagesPath, keeperBody, sentClientKey, keeperHdr)
			if st != http.StatusOK {
				t.Fatalf("keeper stream=%v HTTP %d: %s", stream, st, raw)
			}
			assertNoLegacyProvimuxHeaders(t, respHdr)
			reqID := respHdr.Get(handlers.ProvimuxRequestIDHeader)
			if _, err := uuid.Parse(reqID); err != nil {
				t.Fatalf("keeper stream=%v missing X-Provimux-Request-Id: %q", stream, reqID)
			}
			var receiptRaw []byte
			if !stream {
				receiptRaw = []byte(ojson.GetBytes(raw, handlers.ProvimuxAnsweredAttemptField).Raw)
			} else {
				frames := parseSSEFrames(raw)
				if len(frames) < 2 || frames[len(frames)-1].Event != "message_stop" || frames[len(frames)-2].Event != handlers.ProvimuxAnsweredAttemptEvent {
					t.Fatalf("keeper SSE framing wrong: %+v", frames)
				}
				receiptRaw = []byte(frames[len(frames)-2].Data)
			}
			figuresValidate(t, schemas, "AnsweredAttempt", receiptRaw)
			if gotReq := ojson.GetBytes(receiptRaw, "request_id").String(); gotReq != reqID {
				t.Fatalf("keeper receipt request_id=%q want %q", gotReq, reqID)
			}
		}
	})
}

func TestProvimuxProtocol3OpenAIAndResponsesSSEAndSpoofStripping(t *testing.T) {
	h := newSentHarness(t, sentMatrixConfig)
	useAnsweredBook(t, newSentClock())
	sentLogins(t, h)
	schemas := figuresContractSchemas(t)

	// 1. OpenAI Chat Completions JSON + SSE (with upstream spoofed receipt event and header).
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("chat-completions/stream=%v", stream), func(t *testing.T) {
			reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
				if r.Body != nil {
					_, _ = io.ReadAll(r.Body)
					_ = r.Body.Close()
				}
				hdr := http.Header{"X-Provimux-Request-Id": {"upstream-spoof"}}
				if !stream {
					hdr.Set("Content-Type", "application/json")
					body := `{"id":"chatcmpl-p3","object":"chat.completion","created":1,"model":"provimux-test-lab/provimux-test-router-sent","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}],"usage":{"prompt_tokens":2,"completion_tokens":3,"total_tokens":5},"provimux_answered_attempt":{"gateway_protocol":3,"request_id":"spoof","attempt_id":"spoof","account":"a.aaaaaaaaaaaaaaaaaaaa","entry":null,"api":null,"billing_mode":null,"block_ttls":null,"write_tokens":null}}`
					return &http.Response{StatusCode: http.StatusOK, Header: hdr, Body: io.NopCloser(strings.NewReader(body)), Request: r}, nil
				}
				hdr.Set("Content-Type", "text/event-stream")
				sse := "data: {\"type\":\"provimux.answered_attempt\",\"data\":{\"request_id\":\"spoof\"}}\n\n" +
					"data: {\"id\":\"chatcmpl-p3\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"provimux-test-lab/provimux-test-router-sent\",\"choices\":[{\"index\":0,\"delta\":{\"role\":\"assistant\",\"content\":\"ok\"},\"finish_reason\":null}]}\n\n" +
					"data: {\"id\":\"chatcmpl-p3\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"provimux-test-lab/provimux-test-router-sent\",\"choices\":[{\"index\":0,\"delta\":{},\"finish_reason\":\"stop\"}],\"usage\":{\"prompt_tokens\":2,\"completion_tokens\":3,\"total_tokens\":5}}\n\n" +
					"data: [DONE]\n\n"
				return &http.Response{StatusCode: http.StatusOK, Header: hdr, Body: io.NopCloser(strings.NewReader(sse)), Request: r}, nil
			}))

			st, respHdr, raw := proto3Do(t, h, http.MethodPost, "/v1/chat/completions", chatBody("provimux-test-router", stream, ""), sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
			if st != http.StatusOK {
				t.Fatalf("HTTP %d: %s", st, raw)
			}
			assertNoLegacyProvimuxHeaders(t, respHdr)
			reqID := respHdr.Get(handlers.ProvimuxRequestIDHeader)
			if _, err := uuid.Parse(reqID); err != nil || reqID == "upstream-spoof" {
				t.Fatalf("X-Provimux-Request-Id = %q", reqID)
			}
			var receiptRaw []byte
			if !stream {
				receiptRaw = []byte(ojson.GetBytes(raw, handlers.ProvimuxAnsweredAttemptField).Raw)
			} else {
				frames := parseSSEFrames(raw)
				if len(frames) < 2 || frames[len(frames)-1].Data != "[DONE]" || frames[len(frames)-2].Event != handlers.ProvimuxAnsweredAttemptEvent {
					t.Fatalf("chat SSE framing wrong: %+v", frames)
				}
				if strings.Contains(string(raw), `"spoof"`) {
					t.Fatalf("upstream spoofed receipt leaked into SSE: %s", raw)
				}
				receiptRaw = []byte(frames[len(frames)-2].Data)
			}
			figuresValidate(t, schemas, "AnsweredAttempt", receiptRaw)
			if got := ojson.GetBytes(receiptRaw, "request_id").String(); got != reqID {
				t.Fatalf("receipt request_id = %q, want %q", got, reqID)
			}
			if got := ojson.GetBytes(receiptRaw, "entry").String(); got != "openrouter/provimux-test-lab/provimux-test-routed" {
				t.Fatalf("receipt entry = %q", got)
			}
		})
	}

	// 2. OpenAI Responses JSON + SSE (with spoofed upstream event stripped and terminal response.completed held until EOF).
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("responses/stream=%v", stream), func(t *testing.T) {
			reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
				if r.Body != nil {
					_, _ = io.ReadAll(r.Body)
					_ = r.Body.Close()
				}
				hdr := http.Header{"Content-Type": {"text/event-stream"}, "X-Provimux-Request-Id": {"upstream-spoof"}}
				sse := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_p3\",\"object\":\"response\",\"created_at\":1,\"status\":\"in_progress\",\"model\":\"provimux-test-codex-sent\",\"output\":[]}}\n\n" +
					"event: provimux.answered_attempt\ndata: {\"gateway_protocol\":3,\"request_id\":\"spoof\"}\n\n" +
					"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_p3\",\"object\":\"response\",\"created_at\":1,\"status\":\"completed\",\"model\":\"provimux-test-codex-sent\",\"output\":[{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\",\"annotations\":[]}]}],\"usage\":{\"input_tokens\":2,\"output_tokens\":3,\"total_tokens\":5}}}\n\n"
				return &http.Response{StatusCode: http.StatusOK, Header: hdr, Body: io.NopCloser(strings.NewReader(sse)), Request: r}, nil
			}))

			st, respHdr, raw := proto3Do(t, h, http.MethodPost, "/v1/responses", fmt.Sprintf(`{"model":"provimux-test-codex-key","stream":%t,"input":"hi"}`, stream), sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
			if st != http.StatusOK {
				t.Fatalf("HTTP %d: %s", st, raw)
			}
			assertNoLegacyProvimuxHeaders(t, respHdr)
			reqID := respHdr.Get(handlers.ProvimuxRequestIDHeader)
			if _, err := uuid.Parse(reqID); err != nil {
				t.Fatalf("X-Provimux-Request-Id = %q", reqID)
			}
			if strings.Contains(string(raw), `"spoof"`) {
				t.Fatalf("upstream spoofed receipt leaked: %s", raw)
			}
			var receiptRaw []byte
			if !stream {
				receiptRaw = []byte(ojson.GetBytes(raw, handlers.ProvimuxAnsweredAttemptField).Raw)
			} else {
				frames := parseSSEFrames(raw)
				if len(frames) < 2 || frames[len(frames)-1].Event != "response.completed" || frames[len(frames)-2].Event != handlers.ProvimuxAnsweredAttemptEvent {
					t.Fatalf("responses SSE framing wrong: %+v", frames)
				}
				receiptRaw = []byte(frames[len(frames)-2].Data)
			}
			figuresValidate(t, schemas, "AnsweredAttempt", receiptRaw)
			if got := ojson.GetBytes(receiptRaw, "request_id").String(); got != reqID {
				t.Fatalf("receipt request_id = %q, want %q", got, reqID)
			}
			if got := ojson.GetBytes(receiptRaw, "entry").String(); got != "openai/provimux-test-codex-sent" {
				t.Fatalf("receipt entry = %q", got)
			}
		})
	}

	// 3. OpenAI Responses SSE response.incomplete emits a receipt strictly for reason "max_output_tokens".
	incompleteCases := []struct {
		name        string
		terminal    string
		wantReceipt bool
	}{
		{
			name:        "max_output_tokens",
			terminal:    "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_inc_max\",\"object\":\"response\",\"created_at\":1,\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"},\"model\":\"provimux-test-codex-sent\",\"output\":[{\"id\":\"msg_1\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"incomplete\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\",\"annotations\":[]}]}],\"usage\":{\"input_tokens\":100,\"output_tokens\":16,\"total_tokens\":116}}}\n\n",
			wantReceipt: true,
		},
		{
			name:        "content_filter",
			terminal:    "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_inc_cf\",\"object\":\"response\",\"created_at\":1,\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"content_filter\"},\"model\":\"provimux-test-codex-sent\",\"output\":[],\"usage\":{\"input_tokens\":100,\"output_tokens\":4,\"total_tokens\":104}}}\n\n",
			wantReceipt: false,
		},
		{
			name:        "missing_reason",
			terminal:    "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_inc_none\",\"object\":\"response\",\"created_at\":1,\"status\":\"incomplete\",\"model\":\"provimux-test-codex-sent\",\"output\":[],\"usage\":{\"input_tokens\":100,\"output_tokens\":4,\"total_tokens\":104}}}\n\n",
			wantReceipt: false,
		},
	}
	for _, tc := range incompleteCases {
		t.Run("responses/incomplete/"+tc.name, func(t *testing.T) {
			reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
				if r.Body != nil {
					_, _ = io.ReadAll(r.Body)
					_ = r.Body.Close()
				}
				hdr := http.Header{"Content-Type": {"text/event-stream"}}
				sse := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_inc\",\"object\":\"response\",\"created_at\":1,\"status\":\"in_progress\",\"model\":\"provimux-test-codex-sent\",\"output\":[]}}\n\n" +
					"event: provimux.answered_attempt\ndata: {\"gateway_protocol\":3,\"request_id\":\"spoof\"}\n\n" +
					tc.terminal
				return &http.Response{StatusCode: http.StatusOK, Header: hdr, Body: io.NopCloser(strings.NewReader(sse)), Request: r}, nil
			}))
			st, respHdr, raw := proto3Do(t, h, http.MethodPost, "/v1/responses", `{"model":"provimux-test-codex-key","stream":true,"max_output_tokens":16,"input":"hi"}`, sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
			if st != http.StatusOK {
				t.Fatalf("HTTP %d: %s", st, raw)
			}
			if strings.Contains(string(raw), `"spoof"`) {
				t.Fatalf("upstream spoofed receipt leaked: %s", raw)
			}
			frames := parseSSEFrames(raw)
			if !tc.wantReceipt {
				if strings.Contains(string(raw), handlers.ProvimuxAnsweredAttemptEvent) {
					t.Fatalf("responses incomplete (%s) unexpectedly emitted receipt: %s", tc.name, raw)
				}
				return
			}
			if len(frames) < 2 || frames[len(frames)-1].Event != "response.incomplete" || frames[len(frames)-2].Event != handlers.ProvimuxAnsweredAttemptEvent {
				t.Fatalf("responses incomplete SSE framing wrong: %+v", frames)
			}
			receiptRaw := []byte(frames[len(frames)-2].Data)
			figuresValidate(t, schemas, "AnsweredAttempt", receiptRaw)
			if got, want := ojson.GetBytes(receiptRaw, "request_id").String(), respHdr.Get(handlers.ProvimuxRequestIDHeader); got != want {
				t.Fatalf("receipt request_id = %q, want %q", got, want)
			}
		})
	}
}

func TestProvimuxProtocol3FailClosedNoReceipt(t *testing.T) {
	h := newSentHarness(t, sentMatrixConfig)
	useAnsweredBook(t, newSentClock())
	sentLogins(t, h)

	// 1. Upstream HTTP error (with spoofed provimux_answered_attempt) emits NO receipt and strips spoof.
	t.Run("http-error", func(t *testing.T) {
		reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				_, _ = io.ReadAll(r.Body)
				_ = r.Body.Close()
			}
			return &http.Response{
				StatusCode: http.StatusBadRequest,
				Header:     http.Header{"Content-Type": {"application/json"}, "X-Provimux-Request-Id": {"spoof"}},
				Body:       io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"invalid_request_error","message":"bad"},"provimux_answered_attempt":{"request_id":"spoof"}}`)),
				Request:    r,
			}, nil
		}))
		st, hdr, raw := proto3Do(t, h, http.MethodPost, "/v1/messages", `{"model":"provimux-test-claude-key","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
		if st == http.StatusOK {
			t.Fatalf("expected error, got 200: %s", raw)
		}
		if strings.Contains(string(raw), handlers.ProvimuxAnsweredAttemptField) || hdr.Get(handlers.ProvimuxRequestIDHeader) == "spoof" {
			t.Fatalf("error leaked spoofed receipt/header: hdr=%v body=%s", hdr, raw)
		}
	})

	// 2. Truncated Claude SSE (EOF before message_stop) emits NO receipt.
	t.Run("truncated-claude-sse", func(t *testing.T) {
		reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				_, _ = io.ReadAll(r.Body)
				_ = r.Body.Close()
			}
			sse := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_tr\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"provimux-test-claude-sent\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n" +
				"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"text_delta\",\"text\":\"half\"}}\n\n"
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse)), Request: r}, nil
		}))
		_, _, raw := proto3Do(t, h, http.MethodPost, "/v1/messages", `{"model":"provimux-test-claude-key","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
		if strings.Contains(string(raw), handlers.ProvimuxAnsweredAttemptEvent) {
			t.Fatalf("truncated Claude SSE emitted receipt: %s", raw)
		}
	})

	// 3. Truncated OpenAI Chat SSE (EOF before finish_reason) emits NO receipt.
	t.Run("truncated-openai-sse", func(t *testing.T) {
		reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				_, _ = io.ReadAll(r.Body)
				_ = r.Body.Close()
			}
			sse := "data: {\"id\":\"chatcmpl-tr\",\"object\":\"chat.completion.chunk\",\"created\":1,\"model\":\"provimux-test-lab/provimux-test-router-sent\",\"choices\":[{\"index\":0,\"delta\":{\"content\":\"half\"},\"finish_reason\":null}]}\n\n"
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse)), Request: r}, nil
		}))
		_, _, raw := proto3Do(t, h, http.MethodPost, "/v1/chat/completions", chatBody("provimux-test-router", true, ""), sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
		if strings.Contains(string(raw), handlers.ProvimuxAnsweredAttemptEvent) {
			t.Fatalf("truncated OpenAI SSE emitted receipt: %s", raw)
		}
	})

	// 4. Mid-stream Claude error event emits NO receipt.
	t.Run("mid-stream-error", func(t *testing.T) {
		reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				_, _ = io.ReadAll(r.Body)
				_ = r.Body.Close()
			}
			sse := "event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"id\":\"msg_err\",\"type\":\"message\",\"role\":\"assistant\",\"model\":\"provimux-test-claude-sent\",\"content\":[],\"stop_reason\":null,\"usage\":{\"input_tokens\":5,\"output_tokens\":0}}}\n\n" +
				"event: error\ndata: {\"type\":\"error\",\"error\":{\"type\":\"overloaded_error\",\"message\":\"boom\"}}\n\n"
			return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse)), Request: r}, nil
		}))
		_, _, raw := proto3Do(t, h, http.MethodPost, "/v1/messages", `{"model":"provimux-test-claude-key","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
		if strings.Contains(string(raw), handlers.ProvimuxAnsweredAttemptEvent) {
			t.Fatalf("mid-stream error emitted receipt: %s", raw)
		}
	})

	// 5. Absent account marker (models.answered-by: false): emits NO receipt AND strips upstream spoof!
	t.Run("absent-marker-strips-spoof", func(t *testing.T) {
		hFresh := newSentHarness(t, sentMatrixConfig)
		reviewSet(hFresh, reviewRT(func(r *http.Request) (*http.Response, error) {
			if r.Body != nil {
				_, _ = io.ReadAll(r.Body)
				_ = r.Body.Close()
			}
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"id":"msg_nomark","type":"message","role":"assistant","model":"provimux-test-claude-sent","content":[{"type":"text","text":"ok"}],"stop_reason":"end_turn","stop_sequence":null,"usage":{"input_tokens":1,"output_tokens":1},"provimux_answered_attempt":{"request_id":"spoof"}}`)),
				Request:    r,
			}, nil
		}))
		was := logging.SetProvimuxAnsweredBy(false)
		st, hdr, raw := proto3Do(t, hFresh, http.MethodPost, "/v1/messages", `{"model":"provimux-test-claude-key","max_tokens":16,"messages":[{"role":"user","content":"hi"}]}`, sentClientKey, http.Header{handlers.ProvimuxProtocolHeader: {"3"}})
		logging.SetProvimuxAnsweredBy(was)
		if st != http.StatusOK {
			t.Fatalf("HTTP %d: %s", st, raw)
		}
		assertNoLegacyProvimuxHeaders(t, hdr)
		if strings.Contains(string(raw), handlers.ProvimuxAnsweredAttemptField) {
			t.Fatalf("absent marker leaked/emitted receipt: %s", raw)
		}
	})
}

func TestProvimuxProtocol3WebSocketFramingCorrelationAndSpoofing(t *testing.T) {
	h := newSentHarness(t, sentMatrixConfig)
	useAnsweredBook(t, newSentClock())
	logins := sentLogins(t, h)
	schemas := figuresContractSchemas(t)

	// Configure a second Codex credential for failover testing on the same model.
	const wsModel = "provimux-test-codex-login"
	backupCodex := h.register(&coreauth.Auth{
		ID: "proto3-codex-backup.json", FileName: "proto3-codex-backup.json", Provider: "codex", Status: coreauth.StatusActive,
		Attributes: map[string]string{"auth_kind": "oauth", "priority": "-10", "path": "/provimux-test/auths/proto3-codex-backup.json"},
		Metadata:   map[string]any{"type": "codex", "account_id": "proto3-codex-backup", "access_token": "proto3-codex-backup-token", "expired": sentFar()},
	}, wsModel)
	h.service.coreManager.SetRetryConfig(0, 0, 2)

	// Helper to run one WS turn and return all frames until response.completed.
	runWSTurn := func(t *testing.T, proto string) [][]byte {
		t.Helper()
		hdr := http.Header{"Authorization": {"Bearer " + sentClientKey}}
		if proto != "" {
			hdr.Set(handlers.ProvimuxProtocolHeader, proto)
		}
		conn, _, err := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(h.server.URL, "http")+"/v1/responses", hdr)
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Close()
		if err := conn.WriteMessage(websocket.TextMessage, []byte(`{"type":"response.create","model":"`+wsModel+`","input":[{"type":"message","role":"user","content":"ws-hello"}]}`)); err != nil {
			t.Fatal(err)
		}
		_ = conn.SetReadDeadline(time.Now().Add(5 * time.Second))
		var frames [][]byte
		for {
			_, raw, err := conn.ReadMessage()
			if err != nil {
				t.Fatalf("read WS frame after %d frames: %v", len(frames), err)
			}
			frames = append(frames, append([]byte(nil), raw...))
			evType := ojson.GetBytes(raw, "type").String()
			if evType == "response.completed" {
				return frames
			}
			if evType == "error" {
				t.Fatalf("WS error frame: %s", raw)
			}
		}
	}

	// 1. Negotiated WS turn with upstream spoofed provimux.answered_attempt & spoofed provimux_request_id + failover retry.
	var attempts int
	var mu sync.Mutex
	reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			_, _ = io.ReadAll(r.Body)
			_ = r.Body.Close()
		}
		mu.Lock()
		attempts++
		n := attempts
		mu.Unlock()
		if n == 1 {
			return &http.Response{
				StatusCode: http.StatusServiceUnavailable,
				Header:     http.Header{"Content-Type": {"application/json"}},
				Body:       io.NopCloser(strings.NewReader(`{"error":{"message":"retry me"}}`)),
				Request:    r,
			}, nil
		}
		sse := "event: response.created\ndata: {\"type\":\"response.created\",\"provimux_request_id\":\"upstream-ws-spoof\",\"provimux_account\":\"a.aaaaaaaaaaaaaaaaaaaa\",\"response\":{\"id\":\"resp_ws\",\"object\":\"response\",\"created_at\":1,\"status\":\"in_progress\",\"model\":\"" + wsModel + "\",\"output\":[]}}\n\n" +
			"event: provimux.answered_attempt\ndata: {\"type\":\"provimux.answered_attempt\",\"data\":{\"request_id\":\"upstream-ws-spoof\"}}\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ws\",\"object\":\"response\",\"created_at\":1,\"status\":\"completed\",\"model\":\"" + wsModel + "\",\"output\":[{\"id\":\"msg_ws\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\",\"annotations\":[]}]}],\"usage\":{\"input_tokens\":4,\"output_tokens\":2,\"total_tokens\":6}}}\n\n"
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse)), Request: r}, nil
	}))

	frames := runWSTurn(t, "3")
	if len(frames) < 3 {
		t.Fatalf("expected >= 3 WS frames (created, receipt, completed), got %d", len(frames))
	}
	created := frames[0]
	if ojson.GetBytes(created, "type").String() != "response.created" {
		t.Fatalf("first WS frame is not response.created: %s", created)
	}
	wsReqID := ojson.GetBytes(created, handlers.ProvimuxRequestIDField).String()
	if _, err := uuid.Parse(wsReqID); err != nil || wsReqID == "upstream-ws-spoof" {
		t.Fatalf("response.created provimux_request_id = %q, want valid server UUID", wsReqID)
	}
	for _, field := range logging.ProvimuxFieldNames() {
		if ojson.GetBytes(created, field.Field).Exists() {
			t.Fatalf("negotiated WS response.created leaked legacy field %s: %s", field.Field, created)
		}
	}
	receiptFrame := frames[len(frames)-2]
	if ojson.GetBytes(receiptFrame, "type").String() != handlers.ProvimuxAnsweredAttemptEvent {
		t.Fatalf("frame before response.completed is not %s: %s", handlers.ProvimuxAnsweredAttemptEvent, receiptFrame)
	}
	figuresValidate(t, schemas, "AnsweredAttemptWebSocketFrame", receiptFrame)
	if got := ojson.GetBytes(receiptFrame, "data.request_id").String(); got != wsReqID {
		t.Fatalf("WS receipt request_id=%q != response.created provimux_request_id=%q", got, wsReqID)
	}
	if got := ojson.GetBytes(receiptFrame, "data.account").String(); got != backupCodex.ProvimuxAccountMarker() {
		t.Fatalf("failover WS receipt account=%q, want backup %q", got, backupCodex.ProvimuxAccountMarker())
	}
	for _, f := range frames {
		if bytes.Contains(f, []byte("upstream-ws-spoof")) {
			t.Fatalf("upstream WS spoof leaked: %s", f)
		}
	}

	// 2. Two concurrent negotiated WS sessions get distinct request_ids and isolated receipts.
	reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
		if r.Body != nil {
			_, _ = io.ReadAll(r.Body)
			_ = r.Body.Close()
		}
		sse := "event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_conc\",\"object\":\"response\",\"created_at\":1,\"status\":\"in_progress\",\"model\":\"" + wsModel + "\",\"output\":[]}}\n\n" +
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_conc\",\"object\":\"response\",\"created_at\":1,\"status\":\"completed\",\"model\":\"" + wsModel + "\",\"output\":[{\"id\":\"msg_c\",\"type\":\"message\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"ok\",\"annotations\":[]}]}],\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n"
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/event-stream"}}, Body: io.NopCloser(strings.NewReader(sse)), Request: r}, nil
	}))
	var wg sync.WaitGroup
	ids := make([]string, 2)
	for idx := range 2 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			fs := runWSTurn(t, "3")
			createdID := ojson.GetBytes(fs[0], handlers.ProvimuxRequestIDField).String()
			receiptID := ojson.GetBytes(fs[len(fs)-2], "data.request_id").String()
			if createdID == "" || createdID != receiptID {
				t.Errorf("concurrent WS %d mismatched IDs: created=%q receipt=%q", i, createdID, receiptID)
			}
			ids[i] = createdID
		}(idx)
	}
	wg.Wait()
	if ids[0] == "" || ids[1] == "" || ids[0] == ids[1] {
		t.Fatalf("concurrent WS turns did not receive distinct request_ids: %v", ids)
	}

	// 3. Unnegotiated WS retains legacy provimux_account / provimux_entry and emits NO provimux_request_id or provimux.answered_attempt.
	plainFrames := runWSTurn(t, "")
	plainCreated := plainFrames[0]
	if ojson.GetBytes(plainCreated, handlers.ProvimuxRequestIDField).Exists() {
		t.Fatalf("unnegotiated WS leaked provimux_request_id: %s", plainCreated)
	}
	if acct := ojson.GetBytes(plainCreated, logging.ProvimuxAccountField).String(); acct != logins["codex"].ProvimuxAccountMarker() && acct != backupCodex.ProvimuxAccountMarker() {
		t.Fatalf("unnegotiated WS lost provimux_account: %s", plainCreated)
	}
	for _, f := range plainFrames {
		if ojson.GetBytes(f, "type").String() == handlers.ProvimuxAnsweredAttemptEvent {
			t.Fatalf("unnegotiated WS emitted provimux.answered_attempt: %s", f)
		}
	}
}

func TestProvimuxProtocol3UnnegotiatedParityAndWireBaselines(t *testing.T) {
	h := newSentHarness(t, sentMatrixConfig)
	useAnsweredBook(t, newSentClock())
	sentLogins(t, h)

	// 1. Unnegotiated GET /v1/models across native formats carries ZERO Provimux extension fields.
	for _, tc := range []struct {
		name, path string
		header     http.Header
	}{
		{"openai-plain", "/v1/models", nil},
		{"openai-legacy-include-accounts", "/v1/models?include=accounts", nil},
		{"openai-legacy-include-entries", "/v1/models?include=entries", nil},
		{"openai-legacy-include-both", "/v1/models?include=accounts,entries", nil},
		// date-safe: Anthropic's API version header value, not a timestamp.
		{"claude-native", "/v1/models", http.Header{"Anthropic-Version": {"2023-06-01"}}},
		{"grok-native", "/v1/models", http.Header{"User-Agent": {"grok-shell/0.2.119 (macos; aarch64)"}}},
		{"codex-client-version", "/v1/models?client_version=0.149.1", nil},
	} {
		t.Run("unnegotiated-models/"+tc.name, func(t *testing.T) {
			st, _, raw := proto3Do(t, h, http.MethodGet, tc.path, "", sentClientKey, tc.header)
			if st != http.StatusOK {
				t.Fatalf("%s HTTP %d: %s", tc.name, st, raw)
			}
			for _, forbidden := range []string{`"gateway_protocol"`, `"contract"`, `"accounts"`, `"forecast"`} {
				if bytes.Contains(raw, []byte(forbidden)) {
					t.Fatalf("unnegotiated %s leaked %s: %s", tc.name, forbidden, raw)
				}
			}
		})
	}

	// 2. Upstream wire byte parity: negotiated vs unnegotiated requests send identical upstream method, path, query,
	// headers, and body (proving negotiation adds zero upstream divergence).
	type wireSnapshot struct {
		method, url string
		headers     http.Header
		body        []byte
	}
	captureTurn := func(path, body, proto string) (wireSnapshot, int, http.Header, []byte) {
		var snap wireSnapshot
		reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
			rawBody, _ := io.ReadAll(r.Body)
			_ = r.Body.Close()
			r.Body = io.NopCloser(bytes.NewReader(rawBody))
			snap = wireSnapshot{
				method:  r.Method,
				url:     r.URL.String(),
				headers: r.Header.Clone(),
				body:    bytes.Clone(rawBody),
			}
			return h.stand.RoundTrip(r)
		}))
		extra := http.Header{}
		if proto != "" {
			extra.Set(handlers.ProvimuxProtocolHeader, proto)
		}
		st, hdr, resp := proto3Do(t, h, http.MethodPost, path, body, sentClientKey, extra)
		return snap, st, hdr, resp
	}

	for _, tc := range []struct{ name, path, body string }{
		{"claude-json", "/v1/messages", `{"model":"provimux-test-claude-key","max_tokens":16,"messages":[{"role":"user","content":"wire-parity"}]}`},
		{"claude-sse", "/v1/messages", `{"model":"provimux-test-claude-key","stream":true,"max_tokens":16,"messages":[{"role":"user","content":"wire-parity"}]}`},
		{"openai-json", "/v1/chat/completions", chatBody("provimux-test-router", false, "")},
		{"openai-sse", "/v1/chat/completions", chatBody("provimux-test-router", true, "")},
	} {
		t.Run("wire-parity/"+tc.name, func(t *testing.T) {
			plainWire, stPlain, hdrPlain, respPlain := captureTurn(tc.path, tc.body, "")
			v3Wire, stV3, hdrV3, respV3 := captureTurn(tc.path, tc.body, "3")
			if stPlain != http.StatusOK || stV3 != http.StatusOK {
				t.Fatalf("status plain=%d v3=%d", stPlain, stV3)
			}
			if plainWire.method != v3Wire.method || plainWire.url != v3Wire.url || !bytes.Equal(plainWire.body, v3Wire.body) {
				t.Fatalf("upstream wire diverged:\nplain: %s %s %s\nv3:    %s %s %s", plainWire.method, plainWire.url, plainWire.body, v3Wire.method, v3Wire.url, v3Wire.body)
			}
			// Compare exact upstream header map keys & values ignoring volatile per-request IDs if any.
			if len(plainWire.headers) != len(v3Wire.headers) {
				t.Fatalf("upstream header count diverged: plain=%v v3=%v", plainWire.headers, v3Wire.headers)
			}
			for k, v := range v3Wire.headers {
				if strings.EqualFold(k, "X-Request-Id") || strings.EqualFold(k, "X-Stainless-Retry-Count") {
					continue
				}
				if strings.Join(plainWire.headers[k], "\n") != strings.Join(v, "\n") {
					t.Fatalf("upstream header %s diverged: plain=%v v3=%v", k, plainWire.headers[k], v)
				}
			}
			// Unnegotiated downstream carries legacy X-Provimux-Account and NO X-Provimux-Request-Id / receipt.
			if hdrPlain.Get(logging.ProvimuxAccountHeader) == "" || hdrPlain.Get(handlers.ProvimuxRequestIDHeader) != "" {
				t.Fatalf("unnegotiated downstream headers wrong: account=%q reqID=%q", hdrPlain.Get(logging.ProvimuxAccountHeader), hdrPlain.Get(handlers.ProvimuxRequestIDHeader))
			}
			if bytes.Contains(respPlain, []byte(handlers.ProvimuxAnsweredAttemptField)) || bytes.Contains(respPlain, []byte(handlers.ProvimuxAnsweredAttemptEvent)) {
				t.Fatalf("unnegotiated downstream leaked receipt: %s", respPlain)
			}
			// Negotiated downstream carries X-Provimux-Request-Id + receipt and NO legacy X-Provimux-* headers.
			assertNoLegacyProvimuxHeaders(t, hdrV3)
			if hdrV3.Get(handlers.ProvimuxRequestIDHeader) == "" {
				t.Fatal("negotiated downstream missing X-Provimux-Request-Id")
			}
			if !bytes.Contains(respV3, []byte(handlers.ProvimuxAnsweredAttemptField)) && !bytes.Contains(respV3, []byte(handlers.ProvimuxAnsweredAttemptEvent)) {
				t.Fatalf("negotiated downstream missing receipt: %s", respV3)
			}
		})
	}
}
