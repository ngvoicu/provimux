package logging

import (
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/origin"
)

func enableProvimuxRecordingForTest(t *testing.T) *[]AuthStatement {
	t.Helper()
	restoreShipped := origin.ShippedGatewayForTests(true)
	wasOn := SetProvimuxAnsweredBy(true)
	var mu sync.Mutex
	var recorded []AuthStatement
	SetProvimuxAnsweredWritten(func(s AuthStatement) {
		mu.Lock()
		recorded = append(recorded, s)
		mu.Unlock()
	})
	t.Cleanup(func() {
		SetProvimuxAnsweredWritten(nil)
		SetProvimuxAnsweredBy(wasOn)
		restoreShipped()
	})
	return &recorded
}

func TestProvimuxNegotiatedHTTPDefersNoteUntilReceiptWritten(t *testing.T) {
	gin.SetMode(gin.TestMode)
	stmt := AuthStatement{
		Kind:     "apikey",
		Provider: "claude",
		Host:     "api.anthropic.com",
		Provimux: ProvimuxAnswer{
			Account:    "a.23456723456723456723",
			ModelSent:  "claude-test-model",
			Entry:      "anthropic/claude-test-model",
			Credential: "cred-1",
			Name:       "claude-test-model",
			Client:     "client-1",
		},
	}

	t.Run("unnegotiated notes once on header commit", func(t *testing.T) {
		recorded := enableProvimuxRecordingForTest(t)
		engine := gin.New()
		engine.Use(CPATraceIDMiddleware())
		engine.POST("/", func(c *gin.Context) {
			OfferGinCPAAuthStatement(c, stmt)
			ConfirmGinCPAAuthOffer(c)
			_, _ = c.Writer.Write([]byte("chunk1"))
			c.Writer.Flush()
			_, _ = c.Writer.Write([]byte("chunk2"))
		})
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
		if len(*recorded) != 1 {
			t.Fatalf("recorded %d statements, want 1", len(*recorded))
		}
		if got := rec.Header().Get(ProvimuxAccountHeader); got != stmt.Provimux.Account {
			t.Fatalf("%s = %q, want %q", ProvimuxAccountHeader, got, stmt.Provimux.Account)
		}
	})

	t.Run("negotiated skips header-commit note when stream truncates without receipt", func(t *testing.T) {
		recorded := enableProvimuxRecordingForTest(t)
		engine := gin.New()
		engine.Use(CPATraceIDMiddleware())
		engine.POST("/", func(c *gin.Context) {
			SetGinProvimuxNegotiated(c, "req-truncated")
			OfferGinCPAAuthStatement(c, stmt)
			ConfirmGinCPAAuthOffer(c)
			_, _ = c.Writer.Write([]byte("event: message_start\ndata: {}\n\n"))
			c.Writer.Flush()
		})
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
		if len(*recorded) != 0 {
			t.Fatalf("truncated negotiated stream recorded %d statements, want 0", len(*recorded))
		}
		if got := rec.Header().Get(ProvimuxRequestIDHeader); got != "req-truncated" {
			t.Fatalf("%s = %q, want req-truncated", ProvimuxRequestIDHeader, got)
		}
		if got := rec.Header().Get(ProvimuxAccountHeader); got != "" {
			t.Fatalf("negotiated response leaked %s = %q", ProvimuxAccountHeader, got)
		}
	})

	t.Run("negotiated keep-alive then late confirm preserves headers and notes once on receipt", func(t *testing.T) {
		recorded := enableProvimuxRecordingForTest(t)
		engine := gin.New()
		engine.Use(CPATraceIDMiddleware())
		engine.POST("/", func(c *gin.Context) {
			SetGinProvimuxNegotiated(c, "req-keepalive")
			_, _ = c.Writer.Write([]byte(": keep-alive\n\n"))
			c.Writer.Flush()
			if len(*recorded) != 0 {
				t.Fatalf("keep-alive recorded %d statements, want 0", len(*recorded))
			}

			OfferGinCPAAuthStatement(c, stmt)
			ConfirmGinCPAAuthOffer(c)
			if got := GetGinCPAAuthStatement(c).OnTheWire().Provimux.Account; got != stmt.Provimux.Account {
				t.Fatalf("confirmed account = %q, want %q", got, stmt.Provimux.Account)
			}
			_, _ = c.Writer.Write([]byte("event: provimux.answered_attempt\ndata: {}\n\n"))
			NoteGinProvimuxReceiptWritten(c)
			NoteGinProvimuxReceiptWritten(c)
		})
		rec := httptest.NewRecorder()
		engine.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/", nil))
		if len(*recorded) != 1 {
			t.Fatalf("recorded %d statements, want 1", len(*recorded))
		}
		if (*recorded)[0].Provimux.Account != stmt.Provimux.Account {
			t.Fatalf("recorded account = %q, want %q", (*recorded)[0].Provimux.Account, stmt.Provimux.Account)
		}
		if got := rec.Header().Get(ProvimuxRequestIDHeader); got != "req-keepalive" {
			t.Fatalf("%s = %q, want req-keepalive", ProvimuxRequestIDHeader, got)
		}
		for _, h := range []string{CPAAuthKindHeader, CPAAuthProviderHeader, CPAAuthHostHeader, ProvimuxAccountHeader} {
			if got := rec.Header().Get(h); got != "" {
				t.Fatalf("already-committed headers mutated: %s = %q", h, got)
			}
		}
	})
}
