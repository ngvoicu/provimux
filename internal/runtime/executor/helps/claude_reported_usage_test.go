package helps

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func TestParseClaudeReportedCacheCreation(t *testing.T) {
	for _, tt := range []struct {
		name, counters string
		want           *int64
	}{
		{"omitted", `{}`, nil},
		{"zero", `{"cache_creation_input_tokens":0}`, usage.Int64Ptr(0)},
		{"positive", `{"cache_creation_input_tokens":21}`, usage.Int64Ptr(21)},
		{"max int64", `{"cache_creation_input_tokens":9223372036854775807}`, usage.Int64Ptr(math.MaxInt64)},
		{"null", `{"cache_creation_input_tokens":null}`, nil},
		{"negative", `{"cache_creation_input_tokens":-1}`, nil},
		{"fractional", `{"cache_creation_input_tokens":1.5}`, nil},
		{"string", `{"cache_creation_input_tokens":"0"}`, nil},
		{"boolean", `{"cache_creation_input_tokens":false}`, nil},
		{"overflow", `{"cache_creation_input_tokens":9223372036854775808}`, nil},
	} {
		t.Run(tt.name, func(t *testing.T) {
			payload := `{"usage":` + tt.counters + `}`
			checkReportedCacheCreation(t, ParseClaudeUsage([]byte(payload)).ReportedCacheCreationTokens, tt.want)
			detail, ok := ParseClaudeStreamUsage([]byte("data: " + payload))
			if !ok {
				t.Fatal("SSE usage object was ignored")
			}
			checkReportedCacheCreation(t, detail.ReportedCacheCreationTokens, tt.want)
		})
	}
}

func TestClaudeReportedCacheCreationThroughStreamMerge(t *testing.T) {
	var buffer StreamUsageBuffer
	buffer.ObserveClaudeStream([]byte(`data: {"type":"message_start","message":{"usage":{"cache_creation_input_tokens":21,"cache_creation":{"ephemeral_5m_input_tokens":0,"ephemeral_1h_input_tokens":21}}}}`))
	buffer.ObserveClaudeSSEEvent([]byte("event: message_delta\ndata: {\"usage\":\ndata: {\"output_tokens\":1}}\n\n"))
	detail, ok := buffer.Detail()
	if !ok || detail.OutputTokens != 1 {
		t.Fatal("joined SSE frame did not merge its output tokens")
	}
	checkReportedCacheCreation(t, detail.ReportedCacheCreationTokens, usage.Int64Ptr(21))
	checkReportedCacheCreation(t, detail.CacheCreation5mTokens, usage.Int64Ptr(0))
	checkReportedCacheCreation(t, detail.CacheCreation1hTokens, usage.Int64Ptr(21))

	buffer.ObserveClaudeSSEEvent([]byte("event: message_delta\ndata: {\"usage\":\ndata: {\"cache_creation_input_tokens\":0}}\n\n"))
	buffer.ObserveClaudeStream([]byte(`data: {"usage":{"output_tokens":2}}`))
	detail, _ = buffer.Detail()
	if detail.OutputTokens != 2 || detail.CacheCreationTokens != 21 {
		t.Fatal("reported total changed legacy counters")
	}
	checkReportedCacheCreation(t, detail.ReportedCacheCreationTokens, usage.Int64Ptr(0))

	var fresh StreamUsageBuffer
	fresh.ObserveClaudeStream([]byte(`data: {"usage":{"output_tokens":2}}`))
	detail, _ = fresh.Detail()
	checkReportedCacheCreation(t, detail.ReportedCacheCreationTokens, nil)
}

func TestClaudeZeroOnlyUsagePublication(t *testing.T) {
	traceID := uuid.NewString()
	ctx := usage.WithTraceID(context.Background(), traceID)
	ctx = usage.WithExecutionRequestID(ctx, "older-context-id")
	reporter := NewUsageReporter(ctx, "claude", "claude-main-test", nil)
	type publication struct {
		record      usage.Record
		executionID string
	}
	published := make(chan publication, 2)
	usage.RegisterNamedPlugin(t.Name(), testCreationUsageSink(func(ctx context.Context, record usage.Record) {
		if record.TraceID == traceID {
			published <- publication{record: record, executionID: usage.ExecutionRequestIDFromContext(ctx)}
		}
	}))
	t.Cleanup(func() {
		usage.RegisterNamedPlugin(t.Name(), testCreationUsageSink(func(context.Context, usage.Record) {}))
	})

	var buffer StreamUsageBuffer
	buffer.ObserveClaudeStream([]byte(`data: {"usage":{"cache_creation_input_tokens":0}}`))
	if !buffer.Publish(ctx, reporter) {
		t.Fatal("zero-only SSE usage was not published")
	}
	reporter.PublishAdditionalModel(ctx, "claude-side-test", ParseClaudeUsage([]byte(`{"usage":{"cache_creation_input_tokens":0}}`)))

	deadline := time.NewTimer(5 * time.Second)
	defer deadline.Stop()
	for _, want := range []string{"claude-main-test", "claude-side-test"} {
		select {
		case got := <-published:
			if got.record.Model != want || got.executionID != reporter.RequestID() {
				t.Fatalf("published model %q with execution ID %q, want %q with %q", got.record.Model, got.executionID, want, reporter.RequestID())
			}
			if got.record.RequestID == "" || (got.record.RequestID == got.executionID) != (want == "claude-main-test") {
				t.Fatalf("model %q has record ID %q and execution ID %q", want, got.record.RequestID, got.executionID)
			}
			checkReportedCacheCreation(t, got.record.Detail.ReportedCacheCreationTokens, usage.Int64Ptr(0))
		case <-deadline.C:
			t.Fatalf("zero-only usage for %q did not reach the publisher", want)
		}
	}
}

func checkReportedCacheCreation(t *testing.T, got, want *int64) {
	t.Helper()
	if got == nil || want == nil {
		if got != want {
			t.Fatalf("reported cache creation presence = %t, want %t", got != nil, want != nil)
		}
		return
	}
	if *got != *want {
		t.Fatalf("reported cache creation = %d, want %d", *got, *want)
	}
}

type testCreationUsageSink func(context.Context, usage.Record)

func (sink testCreationUsageSink) HandleUsage(ctx context.Context, record usage.Record) {
	sink(ctx, record)
}
