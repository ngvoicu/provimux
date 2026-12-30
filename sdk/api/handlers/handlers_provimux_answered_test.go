package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/origin"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func TestConfirmAnswerAfterKeepAliveNegotiatedVsUnnegotiated(t *testing.T) {
	gin.SetMode(gin.TestMode)
	restoreShipped := origin.ShippedGatewayForTests(true)
	wasOn := logging.SetProvimuxAnsweredBy(true)
	var recorded []logging.AuthStatement
	logging.SetProvimuxAnsweredWritten(func(s logging.AuthStatement) {
		recorded = append(recorded, s)
	})
	t.Cleanup(func() {
		logging.SetProvimuxAnsweredWritten(nil)
		logging.SetProvimuxAnsweredBy(wasOn)
		restoreShipped()
	})

	const accountMarker = "a.23456723456723456723"
	stmt := logging.AuthStatement{
		Kind:     "apikey",
		Provider: "claude",
		Host:     "api.anthropic.com",
		Provimux: logging.ProvimuxAnswer{
			Account:    accountMarker,
			ModelSent:  "claude-test-model",
			Entry:      "anthropic/claude-test-model",
			Credential: "cred-1",
			Name:       "claude-test-model",
			Client:     "client-1",
		},
	}

	makeSettledCtx := func(t *testing.T) context.Context {
		t.Helper()
		ctx := coreexecutor.WithProvimuxRequest(context.Background())
		ctx = coreexecutor.WithDownstreamWebsocket(ctx)
		ctx = coreexecutor.WithProvimuxDispatch(ctx, coreexecutor.ProvimuxDispatch{
			Account:    accountMarker,
			AuthID:     "cred-1",
			Model:      "claude-test-model",
			Provider:   "claude",
			Kind:       "apikey",
			Host:       "api.anthropic.com",
			Executor:   "claude",
			Attributed: true,
		})
		ctx = usage.WithExecutionRequestID(ctx, "attempt-1")
		ctx = coreexecutor.WithUpstreamAttemptTracker(ctx)
		coreexecutor.MarkUpstreamAttempt(ctx)
		usage.PublishRecord(ctx, usage.Record{
			RequestID: "attempt-1",
			AuthID:    "cred-1",
			Provider:  "claude",
			Model:     "claude-test-model",
		})
		coreexecutor.ProvimuxFinishDispatch(ctx, true)
		return ctx
	}

	t.Run("unnegotiated ConfirmAnswer stays no-op after keep-alive flush", func(t *testing.T) {
		recorded = nil
		engine := gin.New()
		engine.Use(ProvimuxConsumeProtocolMiddleware())
		engine.Use(logging.CPATraceIDMiddleware())
		engine.POST("/v1/messages", func(c *gin.Context) {
			_, _ = c.Writer.Write([]byte(": keep-alive\n\n"))
			c.Writer.Flush()
			logging.OfferGinCPAAuthStatement(c, stmt)
			ConfirmAnswer(c)
			if got := logging.GetGinCPAAuthStatement(c); got != (logging.AuthStatement{}) {
				t.Fatalf("unnegotiated confirmed statement after keep-alive = %+v, want zero", got)
			}
		})
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/v1/messages", nil))
		if len(recorded) != 0 {
			t.Fatalf("recorded %d statements, want 0", len(recorded))
		}
	})

	t.Run("negotiated ConfirmAnswer after keep-alive emits SSE receipt and notes once", func(t *testing.T) {
		recorded = nil
		var receipt []byte
		engine := gin.New()
		engine.Use(ProvimuxConsumeProtocolMiddleware())
		engine.Use(logging.CPATraceIDMiddleware())
		engine.POST("/v1/messages", func(c *gin.Context) {
			ctx := makeSettledCtx(t)
			logging.SetGinProvimuxNegotiated(c, coreexecutor.ProvimuxRequestID(ctx))
			_, _ = c.Writer.Write([]byte(": keep-alive\n\n"))
			c.Writer.Flush()

			logging.OfferGinCPAAuthStatement(c, stmt)
			ConfirmAnswer(c)
			receipt = ProvimuxAnsweredAttemptSSE(c, ctx)
			if len(receipt) == 0 {
				t.Fatal("expected non-empty protocol-3 SSE receipt after keep-alive")
			}
			_, _ = c.Writer.Write(receipt)
			NoteProvimuxReceiptWritten(c)
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		req.Header.Set(ProvimuxProtocolHeader, "3")
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)

		if !strings.Contains(string(receipt), "event: "+ProvimuxAnsweredAttemptEvent) || !strings.Contains(string(receipt), accountMarker) {
			t.Fatalf("unexpected SSE receipt: %s", receipt)
		}
		if len(recorded) != 1 || recorded[0].Provimux.Account != accountMarker {
			t.Fatalf("recorded = %+v, want 1 entry for %s", recorded, accountMarker)
		}
		if got := rec.Header().Get(logging.CPAAuthKindHeader); got != "" {
			t.Fatalf("already-committed header mutated: %s = %q", logging.CPAAuthKindHeader, got)
		}
		if got := rec.Header().Get(logging.ProvimuxRequestIDHeader); got == "" {
			t.Fatalf("missing %s header on committed keep-alive response", logging.ProvimuxRequestIDHeader)
		}
	})

	t.Run("negotiated non-stream JSON after keep-alive attaches receipt and reports attached=true", func(t *testing.T) {
		recorded = nil
		engine := gin.New()
		engine.Use(ProvimuxConsumeProtocolMiddleware())
		engine.Use(logging.CPATraceIDMiddleware())
		engine.POST("/v1/messages", func(c *gin.Context) {
			ctx := makeSettledCtx(t)
			logging.SetGinProvimuxNegotiated(c, coreexecutor.ProvimuxRequestID(ctx))
			_, _ = c.Writer.Write([]byte("\n"))
			c.Writer.Flush()

			logging.OfferGinCPAAuthStatement(c, stmt)
			ConfirmAnswer(c)
			out, attached := ProvimuxAttachAnsweredAttemptJSON(c, ctx, []byte(`{"id":"msg_1"}`))
			if !attached {
				t.Fatal("expected ProvimuxAttachAnsweredAttemptJSON attached=true after keep-alive")
			}
			if !strings.Contains(string(out), `"`+ProvimuxAnsweredAttemptField+`"`) || !strings.Contains(string(out), accountMarker) {
				t.Fatalf("missing receipt in JSON body: %s", out)
			}
			_, _ = c.Writer.Write(out)
			NoteProvimuxReceiptWritten(c)
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		req.Header.Set(ProvimuxProtocolHeader, "3")
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if len(recorded) != 1 {
			t.Fatalf("recorded %d statements, want 1", len(recorded))
		}
	})

	t.Run("negotiated non-stream invalid JSON reports attached=false and notes zero times", func(t *testing.T) {
		recorded = nil
		engine := gin.New()
		engine.Use(ProvimuxConsumeProtocolMiddleware())
		engine.Use(logging.CPATraceIDMiddleware())
		engine.POST("/v1/messages", func(c *gin.Context) {
			ctx := makeSettledCtx(t)
			logging.SetGinProvimuxNegotiated(c, coreexecutor.ProvimuxRequestID(ctx))
			logging.OfferGinCPAAuthStatement(c, stmt)
			ConfirmAnswer(c)
			_, attached := ProvimuxAttachAnsweredAttemptJSON(c, ctx, []byte(`not-json`))
			if attached {
				t.Fatal("expected attached=false for non-JSON body")
			}
			_, _ = c.Writer.Write([]byte(`not-json`))
		})
		req := httptest.NewRequest(http.MethodPost, "/v1/messages", nil)
		req.Header.Set(ProvimuxProtocolHeader, "3")
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, req)
		if len(recorded) != 0 {
			t.Fatalf("recorded %d statements, want 0", len(recorded))
		}
	})
}

func TestStripProvimuxAnsweredAttemptJSONDuplicateKeys(t *testing.T) {
	input := []byte(`{"id":"msg_1","provimux_answered_attempt":{"request_id":"s1"},"role":"assistant","provimux_answered_attempt":{"request_id":"s2"},"provimux_answered_attempt":{"request_id":"s3"}}`)
	cleaned := StripProvimuxAnsweredAttemptJSON(input)
	if strings.Contains(string(cleaned), ProvimuxAnsweredAttemptField) {
		t.Fatalf("duplicate %s survived stripping: %s", ProvimuxAnsweredAttemptField, cleaned)
	}
	var parsed map[string]any
	if err := json.Unmarshal(cleaned, &parsed); err != nil {
		t.Fatalf("cleaned payload is invalid JSON (%v): %s", err, cleaned)
	}
	if parsed["id"] != "msg_1" || parsed["role"] != "assistant" {
		t.Fatalf("unexpected remaining fields: %+v", parsed)
	}
	if _, exists := parsed[ProvimuxAnsweredAttemptField]; exists {
		t.Fatalf("parsed map still contains %s: %+v", ProvimuxAnsweredAttemptField, parsed)
	}
}

func TestIsProvimuxReceiptJSONPayloadDuplicateType(t *testing.T) {
	cases := []struct {
		name  string
		input string
		want  bool
	}{
		{name: "duplicate-type-second-wins", input: `{"type":"ping","type":"provimux.answered_attempt","data":{"request_id":"spoof"}}`, want: true},
		{name: "duplicate-type-first-wins", input: `{"type":"provimux.answered_attempt","type":"ping"}`, want: true},
		{name: "triple-type-last-wins", input: `{"type":"ping","type":"pong","type":"provimux.answered_attempt"}`, want: true},
		{name: "nested-type-ignored", input: `{"type":"ping","nested":{"type":"provimux.answered_attempt"}}`, want: false},
		{name: "normal-event", input: `{"type":"content_block_delta","delta":{"text":"hi"}}`, want: false},
		{name: "json-array", input: `[{"type":"provimux.answered_attempt"}]`, want: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := IsProvimuxReceiptJSONPayload([]byte(tc.input)); got != tc.want {
				t.Fatalf("IsProvimuxReceiptJSONPayload(%s) = %v, want %v", tc.input, got, tc.want)
			}
		})
	}
}
