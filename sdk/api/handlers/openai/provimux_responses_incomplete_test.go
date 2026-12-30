package openai

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/origin"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func TestResponsesSSEFramerIncompleteReceiptGating(t *testing.T) {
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
		Provider: "codex",
		Host:     "api.openai.com",
		Provimux: logging.ProvimuxAnswer{
			Account:    accountMarker,
			ModelSent:  "gpt-test-model",
			Entry:      "openai/gpt-test-model",
			Credential: "cred-1",
			Name:       "gpt-test-model",
			Client:     "client-1",
		},
	}

	makeSettledCtx := func() context.Context {
		ctx := coreexecutor.WithProvimuxRequest(context.Background())
		ctx = coreexecutor.WithDownstreamWebsocket(ctx)
		ctx = coreexecutor.WithProvimuxDispatch(ctx, coreexecutor.ProvimuxDispatch{
			Account:    accountMarker,
			AuthID:     "cred-1",
			Model:      "gpt-test-model",
			Provider:   "codex",
			Kind:       "apikey",
			Host:       "api.openai.com",
			Executor:   "codex",
			Attributed: true,
		})
		ctx = usage.WithExecutionRequestID(ctx, "attempt-inc-1")
		ctx = coreexecutor.WithUpstreamAttemptTracker(ctx)
		coreexecutor.MarkUpstreamAttempt(ctx)
		usage.PublishRecord(ctx, usage.Record{
			RequestID: "attempt-inc-1",
			AuthID:    "cred-1",
			Provider:  "codex",
			Model:     "gpt-test-model",
		})
		coreexecutor.ProvimuxFinishDispatch(ctx, true)
		return ctx
	}

	cases := []struct {
		name           string
		terminalFrame  string
		injectTermErr  bool
		wantHeld       bool
		wantReceipt    bool
		wantRecorded   int
		wantEventAfter string
	}{
		{
			name:           "max_output_tokens holds terminal and emits receipt",
			terminalFrame:  "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_1\",\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n",
			wantHeld:       true,
			wantReceipt:    true,
			wantRecorded:   1,
			wantEventAfter: "event: response.incomplete",
		},
		{
			name:          "content_filter emits no receipt",
			terminalFrame: "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_2\",\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"content_filter\"}}}\n\n",
			wantHeld:      false,
			wantReceipt:   false,
			wantRecorded:  0,
		},
		{
			name:          "missing incomplete_details emits no receipt",
			terminalFrame: "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_3\",\"status\":\"incomplete\"}}\n\n",
			wantHeld:      false,
			wantReceipt:   false,
			wantRecorded:  0,
		},
		{
			name:          "empty reason emits no receipt",
			terminalFrame: "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_4\",\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"\"}}}\n\n",
			wantHeld:      false,
			wantReceipt:   false,
			wantRecorded:  0,
		},
		{
			name:          "max_output_tokens with terminalError emits no receipt",
			terminalFrame: "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_5\",\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n",
			injectTermErr: true,
			wantHeld:      true,
			wantReceipt:   false,
			wantRecorded:  0,
		},
		{
			name:          "duplicate conflicting reason emits no receipt",
			terminalFrame: "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_6\",\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\",\"reason\":\"content_filter\"}}}\n\n",
			wantHeld:      false,
			wantReceipt:   false,
			wantRecorded:  0,
		},
		{
			name:          "response.incomplete with embedded response.error emits no receipt",
			terminalFrame: "event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_7\",\"status\":\"incomplete\",\"error\":{\"message\":\"boom\"},\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n",
			wantHeld:      false,
			wantReceipt:   false,
			wantRecorded:  0,
		},
		{
			name:           "response.completed unchanged",
			terminalFrame:  "event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_8\",\"status\":\"completed\"}}\n\n",
			wantHeld:       true,
			wantReceipt:    true,
			wantRecorded:   1,
			wantEventAfter: "event: response.completed",
		},
		{
			name:           "response.done unchanged",
			terminalFrame:  "event: response.done\ndata: {\"type\":\"response.done\",\"response\":{\"id\":\"resp_9\",\"status\":\"completed\"}}\n\n",
			wantHeld:       true,
			wantReceipt:    true,
			wantRecorded:   1,
			wantEventAfter: "event: response.done",
		},
		{
			name:          "response.failed unchanged",
			terminalFrame: "event: response.failed\ndata: {\"type\":\"response.failed\",\"response\":{\"id\":\"resp_10\",\"status\":\"failed\",\"error\":{\"message\":\"fail\"}}}\n\n",
			wantHeld:      false,
			wantReceipt:   false,
			wantRecorded:  0,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			recorded = nil
			var out bytes.Buffer
			var heldBeforeFlush bool
			var confirmedAccount string

			engine := gin.New()
			engine.Use(handlers.ProvimuxConsumeProtocolMiddleware())
			engine.Use(logging.CPATraceIDMiddleware())
			engine.POST("/v1/responses", func(c *gin.Context) {
				ctx := makeSettledCtx()
				logging.SetGinProvimuxNegotiated(c, coreexecutor.ProvimuxRequestID(ctx))
				logging.OfferGinCPAAuthStatement(c, stmt)
				handlers.ConfirmAnswer(c)
				confirmedAccount = logging.GetGinCPAAuthStatement(c).Provimux.Account
				framer := &responsesSSEFramer{provimuxFraming: provimuxFraming{
					provimuxNegotiated: true,
					provimuxCtx:        ctx,
				}}
				framer.WriteChunk(&out, []byte("event: response.created\ndata: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_x\",\"status\":\"in_progress\"}}\n\n"))
				framer.WriteChunk(&out, []byte(tc.terminalFrame))
				heldBeforeFlush = len(framer.heldTerminal) > 0
				if tc.injectTermErr {
					framer.terminalError = &interfaces.ErrorMessage{StatusCode: http.StatusBadGateway}
				}
				framer.flushHeldTerminal(c, &out, true)
			})
			req := httptest.NewRequest(http.MethodPost, "/v1/responses", nil)
			req.Header.Set(handlers.ProvimuxProtocolHeader, "3")
			rec := httptest.NewRecorder()
			engine.ServeHTTP(rec, req)

			if heldBeforeFlush != tc.wantHeld {
				t.Fatalf("heldBeforeFlush = %v, want %v (out=%s)", heldBeforeFlush, tc.wantHeld, out.String())
			}
			body := out.String()
			receiptMarker := "event: " + handlers.ProvimuxAnsweredAttemptEvent
			receiptIdx := strings.Index(body, receiptMarker)
			if (receiptIdx >= 0) != tc.wantReceipt {
				t.Fatalf("receipt present = %v, want %v (out=%s)", receiptIdx >= 0, tc.wantReceipt, body)
			}
			if tc.wantReceipt {
				if confirmedAccount != accountMarker {
					t.Fatalf("confirmedAccount = %q, want %q", confirmedAccount, accountMarker)
				}
				termIdx := strings.Index(body, tc.wantEventAfter)
				if termIdx < 0 || receiptIdx >= termIdx {
					t.Fatalf("expected receipt before %q, got: %s", tc.wantEventAfter, body)
				}
				lines := strings.Split(body[receiptIdx:], "\n")
				if len(lines) < 2 || !strings.HasPrefix(lines[1], "data: ") {
					t.Fatalf("malformed receipt SSE frame: %s", body[receiptIdx:])
				}
				receiptJSON := strings.TrimPrefix(lines[1], "data: ")
				if got := ojson.Get(receiptJSON, "account").String(); got != accountMarker {
					t.Fatalf("receipt account = %q, want %q", got, accountMarker)
				}
			}
			if len(recorded) != tc.wantRecorded {
				t.Fatalf("recorded receipt notifications = %d, want %d", len(recorded), tc.wantRecorded)
			}
		})
	}
}
