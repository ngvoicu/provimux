package savings

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/kvstore"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	runtime "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/httptransport"
)

type receiptTransport func(*http.Request) (*http.Response, error)

func (f receiptTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func receiptCatalog(t *testing.T, providers ...string) (*readings.Catalog, time.Time) {
	t.Helper()
	data, err := os.ReadFile("../readings/testdata/examples.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		readings.Meta
		Providers []json.RawMessage `json:"providers"`
		Cases     []struct {
			ID       string          `json:"id"`
			Snapshot json.RawMessage `json:"snapshot"`
		} `json:"cases"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	now, err := time.Parse(time.RFC3339Nano, string(fixture.GeneratedAt))
	if err != nil {
		t.Fatal(err)
	}
	var alternate json.RawMessage
	if len(providers) == 1 && providers[0] == "deepseek" {
		for _, vector := range fixture.Cases {
			if vector.ID == "deepseek-off-peak-before" {
				alternate = vector.Snapshot
			}
		}
	}
	fixture.Directory = readings.Directory{Providers: providers, PIRoutes: []readings.PIWay{}}
	client, err := readings.NewClient(readings.Options{Now: func() time.Time { return now }, Providers: providers, Transport: receiptTransport(func(req *http.Request) (*http.Response, error) {
		var body []byte
		var err error
		switch req.URL.Path {
		case "/api/v3/meta":
			body, err = json.Marshal(fixture.Meta)
		default:
			if alternate != nil && req.URL.Path == "/api/v3/readings/deepseek" {
				body = alternate
				break
			}
			id := strings.TrimPrefix(req.URL.Path, "/api/v3/readings/")
			for _, raw := range fixture.Providers {
				var shard struct {
					Provider string `json:"provider"`
				}
				if json.Unmarshal(raw, &shard) == nil && shard.Provider == id {
					body, err = json.Marshal(readings.One[json.RawMessage]{Meta: fixture.Snapshot, Data: raw})
					break
				}
			}
			if body == nil && err == nil {
				err = fmt.Errorf("unexpected path %s", req.URL.Path)
			}
		}
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	return client.Held(), now
}

func TestClaudeReceiptJSONAndSSEThroughUsagePublisher(t *testing.T) {
	catalog, at := receiptCatalog(t, "claude-subscription")
	bolt, err := kvstore.OpenBoltStore(filepath.Join(t.TempDir(), "kv.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bolt.Close() })
	r := newRecorder(options{useReceipts: true, now: func() time.Time { return at }, location: time.UTC, store: func() (localStore, error) { return bolt, nil }})
	r.changeScopeLocked(true, "")
	on := logging.ProvimuxAnsweredBy()
	logging.SetProvimuxAnsweredBy(true)
	t.Cleanup(func() { logging.SetProvimuxAnsweredBy(on) })
	auth := &auth.Auth{ID: "test-claude", Provider: "claude", Attributes: map[string]string{"auth_kind": "oauth"},
		Metadata: map[string]any{"access_token": "fixture-oauth-bearer"}}
	turn := executor.WithProvimuxRequest(t.Context())
	start := []byte(`data: {"type":"message_start","message":{"usage":{"input_tokens":10,"output_tokens":5,"cache_creation_input_tokens":100000,"speed":"standard"}}}`)
	tests := []struct {
		name    string
		frames  [][]byte
		want    *int64
		success bool
	}{
		{name: "JSON omitted", frames: [][]byte{[]byte(`{"usage":{"input_tokens":10,"output_tokens":5,"speed":"standard"}}`)}, success: true},
		{name: "JSON zero", frames: [][]byte{[]byte(`{"usage":{"input_tokens":10,"output_tokens":5,"speed":"standard","cache_creation_input_tokens":0}}`)}, want: new(int64(0)), success: true},
		{name: "SSE omitted", frames: [][]byte{[]byte(`data: {"type":"message_start","message":{"usage":{"input_tokens":10,"output_tokens":5,"speed":"standard"}}}`)}, success: true},
		{name: "SSE zero", frames: [][]byte{[]byte(`data: {"type":"message_delta","usage":{"input_tokens":10,"output_tokens":5,"speed":"standard","cache_creation_input_tokens":0}}`)}, want: new(int64(0)), success: true},
		{name: "SSE retains reported total", frames: [][]byte{start, []byte(`data: {"type":"message_delta","usage":{"output_tokens":5}}`)}, want: new(int64(100000)), success: true},
		{name: "SSE explicit zero replaces total", frames: [][]byte{start, []byte(`data: {"type":"message_delta","usage":{"output_tokens":5,"cache_creation_input_tokens":0}}`)}, want: new(int64(0)), success: true},
		{name: "failed dispatch", frames: [][]byte{start}, want: new(int64(100000))},
		{name: "fresh retry omitted", frames: [][]byte{[]byte(`data: {"type":"message_delta","usage":{"input_tokens":10,"output_tokens":5,"speed":"standard"}}`)}, success: true},
	}
	ctx := turn
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			ctx = executor.ProvimuxResetUpstreamAttempt(ctx)
			var observed executor.ProvimuxSettledUsage
			dispatch := executor.ProvimuxDispatch{
				Catalog: catalog, At: at, Location: time.UTC, Account: "test-opaque-account",
				AuthID: auth.ID, Provider: "claude", Kind: "oauth", Model: "claude-fable-5-2", Executor: "claude",
				Resolve: func(executor.ProvimuxSentRequest) readings.Ref { return "claude-subscription/claude-fable-5-2" },
				BillingMode: func(unified, overage string) (string, bool) {
					return runtime.ClaudeAnswerBillingMode(auth, unified, overage)
				},
				Publish: func(_ctx context.Context, answer executor.ProvimuxSettledUsage) {
					observed = answer
					r.recordUsage(answer)
				},
			}
			ctx = executor.WithProvimuxDispatch(ctx, dispatch)
			req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://api.anthropic.com/v1/messages",
				strings.NewReader(`{"model":"claude-fable-5-2","cache_control":{"type":"ephemeral"}}`))
			if err != nil {
				t.Fatal(err)
			}
			req.Header.Set("Content-Type", "application/json")
			client := httptransport.Decorate(ctx, &http.Client{Transport: receiptTransport(func(req *http.Request) (*http.Response, error) {
				header := make(http.Header)
				header.Set("Anthropic-Ratelimit-Unified-Status", " ALLOWED_WARNING ")
				return &http.Response{Request: req, StatusCode: 200, Header: header, Body: io.NopCloser(strings.NewReader("untouched"))}, nil
			})})
			resp, err := client.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			body, err := io.ReadAll(resp.Body)
			_ = resp.Body.Close()
			if err != nil || string(body) != "untouched" {
				t.Fatal("sent decorator changed the response body")
			}
			executor.MarkUpstreamAttempt(ctx)
			reporter := helps.NewUsageReporter(ctx, "claude", "claude-fable-5-2", auth)
			var usageDetail usage.Detail
			if test.frames[0][0] == '{' {
				usageDetail = helps.ParseClaudeUsage(test.frames[0])
			} else {
				for _, frame := range test.frames {
					update, ok := helps.ParseClaudeStreamUsage(frame)
					if !ok {
						t.Fatalf("usage frame did not parse: %s", frame)
					}
					usageDetail = helps.MergeStreamUsageDetail(usageDetail, update)
				}
			}
			reporter.Publish(ctx, usageDetail)
			executor.ProvimuxFinishDispatch(ctx, test.success)
			r.saveReceipts(t.Context())
			value, found, err := bolt.KVGet(t.Context(), receiptPrefix+at.Format(time.DateOnly)+":"+reporter.RequestID())
			var got receipt
			if err != nil || !found || json.Unmarshal(value, &got) != nil {
				t.Fatalf("receipt not readable: %v", err)
			}
			if got.RequestID != executor.ProvimuxRequestID(turn) || observed.AttemptID != reporter.RequestID() ||
				(got.Counts.ReportedCacheCreationTokens == nil) != (test.want == nil) || deref(got.Counts.ReportedCacheCreationTokens) != deref(test.want) {
				t.Fatalf("receipt identity or write presence: %s", value)
			}
			if !test.success {
				if got.Attempt != nil || got.Amounts.Charged != nil || got.Outcome != "failed" {
					t.Fatalf("failed attempt got a valuation: %s", value)
				}
				return
			}
			if got.Attempt == nil || got.Attempt.BillingMode == nil || *got.Attempt.BillingMode != "included" ||
				got.Amounts.Reference == nil || got.Amounts.Charged == nil || *got.Amounts.Charged.Total != 0 ||
				got.Counts.Input.UncachedTokens != 10 || got.Counts.Output.TotalTokens != 5 {
				t.Fatalf("winning handoff: %s", value)
			}
			if test.want == nil {
				if got.Attempt.WriteTokens != nil || got.Amounts.Reference.Write != nil {
					t.Fatalf("omitted write was valued: %s", value)
				}
			} else {
				split := got.Attempt.WriteTokens
				wantUSD := float64(*test.want) * 10 / 1e6
				if split == nil || split.Five == nil || split.Hour == nil || *split.Five != *test.want || *split.Hour != 0 ||
					got.Amounts.Reference.Write == nil || *got.Amounts.Reference.Write != wantUSD {
					t.Fatalf("reported write was not partitioned and valued: %s", value)
				}
			}
			t.Logf("%d bytes for settled JSON receipt", len(value))
		})
	}
}

func TestSettledReceiptPreservesPriceSource(t *testing.T) {
	at := time.Now().UTC()
	snapshot := readings.Snapshot{ContractVersion: 3, DatasetVersion: "test", GeneratedAt: readings.Instant(at.Format(time.RFC3339Nano))}
	for _, source := range []string{"litellm", "future-x"} {
		catalog, err := readings.BuildCatalog(snapshot, readings.ProviderReadings{
			Provider: "openai", Readings: []readings.Reading{{Model: "fixture", Price: readings.Price{Source: &source}}},
		})
		if err != nil {
			t.Fatal(err)
		}
		got := makeReceipt(executor.ProvimuxSettledUsage{
			Catalog: catalog, Entry: "openai/fixture", At: at, Primary: true, Confirmed: true,
			Record: usage.Record{RequestID: uuid.NewString(), Detail: usage.Detail{
				TokenBreakdown: usage.NewIndependentTokenBreakdown(100, 0, 0, 1, 0, 101),
			}},
		})
		if got.Stamp == nil || got.Stamp.Source == nil || *got.Stamp.Source != source {
			t.Fatalf("receipt stamp %+v, want source %q", got.Stamp, source)
		}
		if got.Amounts.Listed.Total != nil || got.Amounts.Charged != nil {
			t.Fatalf("source %q alone established a price or charge: %+v", source, got.Amounts)
		}
	}
}

func TestConditionalReceiptRatesAndWholeInput(t *testing.T) {
	catalog, at := receiptCatalog(t, "anthropic", "claude-subscription", "openai", "devin", "deepseek", "google")
	recordOf := func(entry readings.Ref, whole, cached, writes int64, tier, region string, batch bool) executor.ProvimuxSettledUsage {
		u := whole - cached - writes
		b := usage.NewIndependentTokenBreakdown(u, cached, writes, 100, 25, whole+125)
		return executor.ProvimuxSettledUsage{Catalog: catalog, Entry: entry, At: at, Day: at.Format(time.DateOnly), TZ: "UTC",
			Primary: true, Confirmed: true, Record: usage.Record{RequestID: uuid.NewString(), ResponseServiceTier: tier,
				Detail: usage.Detail{TokenBreakdown: b}},
			Facts: readings.Facts{Equalities: readings.Equalities{API: new("responses"), Batch: &batch, Region: &region, CacheHint: new("30m")}},
		}
	}
	for _, test := range []struct {
		whole int64
		want  float64
	}{{272000, 2}, {272001, 4}} {
		a := recordOf("openai/gpt-6.2-sol", test.whole, 30000, 20000, "standard", "global", false)
		got := makeReceipt(a)
		if got.Facts.InputTokens == nil || *got.Facts.InputTokens != test.whole || got.Rates.Input == nil || *got.Rates.Input != test.want ||
			got.Counts.Output.TotalTokens != 125 {
			t.Fatalf("whole input threshold %d: %+v", test.whole, got)
		}
	}
	for _, test := range []struct {
		whole      int64
		hints      []*readings.TTL
		five, hour *int64
		total      int64
		want       *float64
	}{
		{200000, []*readings.TTL{new(readings.FiveMinutes)}, nil, nil, 100000, new(1.0)},
		{200001, []*readings.TTL{new(readings.FiveMinutes)}, nil, nil, 100000, new(1.0)},
		{450000, nil, new(int64(100000)), new(int64(250000)), 350000, new(5.0)},
		{450000, []*readings.TTL{new(readings.FiveMinutes), new(readings.OneHour)}, nil, nil, 350000, nil},
		{450000, []*readings.TTL{new(readings.FiveMinutes), nil}, new(int64(100000)), nil, 350000, nil},
	} {
		a := recordOf("anthropic/claude-fable-5-2", test.whole, 10000, test.total, "standard", "global", false)
		a.Facts.API, a.Provider, a.BlockTTLs = new("messages"), "claude", test.hints
		a.Record.Detail.ReportedCacheCreationTokens = &test.total
		a.Record.Detail.CacheCreation5mTokens, a.Record.Detail.CacheCreation1hTokens = test.five, test.hour
		got := makeReceipt(a)
		if got.Facts.InputTokens == nil || *got.Facts.InputTokens != test.whole || got.Amounts.Listed == nil ||
			(test.want == nil) != (got.Amounts.Listed.Write == nil) || test.want != nil && *got.Amounts.Listed.Write != *test.want {
			t.Fatalf("Claude %d %v: %+v", test.whole, test.hints, got)
		}
	}
	for _, test := range []struct {
		whole int64
		read  float64
	}{{200000, 0.2}, {200001, 0.4}} {
		a := recordOf("google/gemini-3.1-pro-preview", test.whole, 30000, 20000, "standard", "global", false)
		a.Facts.API, a.Facts.Batch = nil, nil
		got := makeReceipt(a)
		if got.Rates.CacheRead == nil || *got.Rates.CacheRead != test.read || got.Rates.Input != nil {
			t.Fatalf("Gemini whole-input threshold %d: %+v", test.whole, got.Rates)
		}
	}
	peakCatalog, _ := receiptCatalog(t, "deepseek")
	for _, test := range []struct {
		offset time.Duration
		rate   float64
	}{
		{24*time.Hour + 2*time.Hour, 0.66},
		{48*time.Hour + 59*time.Minute, 0.66},
		{48*time.Hour + time.Hour, 1.32},
		{48*time.Hour + 4*time.Hour, 0.66},
		{48*time.Hour + 6*time.Hour, 1.32},
		{48*time.Hour + 10*time.Hour, 0.66},
	} {
		a := recordOf("deepseek/deepseek-v4-pro", 1000, 100, 0, "standard", "global", false)
		a.At, a.Facts.API, a.Catalog = at.Add(test.offset), nil, peakCatalog
		got := makeReceipt(a)
		if got.Rates.Input == nil || *got.Rates.Input != test.rate {
			t.Fatalf("UTC window %s: %+v", a.At, got.Rates)
		}
	}
	metered := recordOf("devin/swe-2-1-lightning", 1000, 100, 0, "standard", "global", false)
	metered.Kind, metered.Facts.API = "oauth", nil
	gotMetered := makeReceipt(metered)
	if gotMetered.Basis != "per_use" || gotMetered.Amounts.Charged == nil || gotMetered.Amounts.Charged.Total == nil ||
		gotMetered.Reference == nil || gotMetered.Reference.Status != "unknown" {
		t.Fatalf("own per-use tariff and missing reference: %+v", gotMetered)
	}
	for _, mode := range []*string{nil, new("included"), new("usage_credits")} {
		a := recordOf("claude-subscription/claude-fable-5-2", 150000, 10000, 100000, "standard", "global", false)
		a.Provider, a.Kind, a.Facts.API, a.Facts.BillingMode = "claude", "oauth", new("messages"), mode
		a.BlockTTLs = []*readings.TTL{new(readings.FiveMinutes)}
		a.Record.Detail.ReportedCacheCreationTokens = new(int64(100000))
		got := makeReceipt(a)
		if got.Amounts.Reference == nil || got.Amounts.Reference.Total == nil {
			t.Fatalf("missing independent reference for %+v", mode)
		}
		switch {
		case mode == nil && got.Amounts.Charged != nil:
			t.Fatal("unknown mode asserted a charge")
		case mode != nil && *mode == "included" && (got.Amounts.Charged == nil || *got.Amounts.Charged.Total != 0):
			t.Fatal("included did not charge zero")
		case mode != nil && *mode == "usage_credits" && (got.Amounts.Charged == nil || *got.Amounts.Charged.Total == 0):
			t.Fatal("credits did not apply the own tariff")
		}
	}
	a := recordOf("openai/gpt-6.2-sol", 272001, 30000, 20000, "priority", "regional", false)
	got := makeReceipt(a)
	if got.Rates.Input == nil || *got.Rates.Input != 8.8 {
		t.Fatalf("priority/region intersection: %+v", got.Rates)
	}
	a.Facts.Batch = new(true)
	if got := makeReceipt(a); got.Rates.Input != nil {
		t.Fatalf("unpublished batch/priority intersection: %+v", got.Rates)
	}
	a = recordOf("openai/gpt-6.2-sol", 272001, 30000, 20000, "ultrafast", "regional", false)
	before := makeReceipt(a)
	a.At = a.At.AddDate(0, 7, 0)
	after := makeReceipt(a)
	if before.Rates.Input == nil || *before.Rates.Input != 13.2 || after.Rates.Input == nil || *after.Rates.Input != 26.4 {
		t.Fatalf("dated regime: before=%+v after=%+v", before.Rates, after.Rates)
	}
	a.At = at.Add(-time.Nanosecond)
	if got := makeReceipt(a); got.Rates.Input != nil {
		t.Fatal("a newer catalog valued an earlier dispatch")
	}
}

func TestPartialReceiptPreservesKnownZeroAndSignedSaving(t *testing.T) {
	counts := receiptCounts{TokenBreakdown: usage.NewIndependentTokenBreakdown(100, 0, 100, 0, 0, 200),
		WriteTokens: map[string]*int64{"5m": new(int64(100)), "1h": new(int64(0))}}
	zero := valueText(counts, &counts.Input.TotalTokens, &UnitRates{Input: new(0.0), CacheWrite: map[string]*float64{"5m": new(0.0)}}, true, true)
	if zero.Total == nil || *zero.Total != 0 || zero.Write == nil || *zero.Write != 0 {
		t.Fatalf("published zero rate was lost: %+v", zero)
	}
	partial := valueText(counts, &counts.Input.TotalTokens, &UnitRates{Input: new(8.0)}, true, true)
	if partial.Total != nil || partial.Input == nil || *partial.Input != 0.0008 || partial.Output == nil || partial.Write != nil {
		t.Fatalf("partial coverage: %+v", partial)
	}
	val := valueText(counts, &counts.Input.TotalTokens, &UnitRates{Input: new(8.0), CacheWrite: map[string]*float64{"5m": new(10.0)}}, true, true)
	if val.Savings == nil || *val.Savings >= 0 {
		t.Fatalf("write premium did not produce signed saving: %+v", val)
	}
}
