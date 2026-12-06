package auth

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	coreusage "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

func TestExecuteStream_PreHandoffCancelPublishesSingleFailedSavingsReceipt(t *testing.T) {
	const model = "gpt-5.6-terra"

	tests := []struct {
		name      string
		authID    string
		attemptID string
		bootstrap bool
	}{
		{
			name:      "execute_stream_error",
			authID:    "auth-provimux-canceled-stream-exec",
			attemptID: "attempt-canceled-exec",
		},
		{
			name:      "bootstrap_cancel",
			authID:    "auth-provimux-canceled-stream-bootstrap",
			attemptID: "attempt-canceled-bootstrap",
			bootstrap: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			reg := registry.GetGlobalRegistry()
			reg.RegisterClient(tc.authID, "codex", []*registry.ModelInfo{{ID: model}})
			t.Cleanup(func() { reg.UnregisterClient(tc.authID) })

			m := NewManager(nil, nil, nil)
			if _, err := m.Register(context.Background(), &Auth{
				ID:       tc.authID,
				Provider: "codex",
				Status:   StatusActive,
			}); err != nil {
				t.Fatalf("register auth: %v", err)
			}

			var (
				mu        sync.Mutex
				published []cliproxyexecutor.ProvimuxSettledUsage
				lastCtx   context.Context
			)
			m.SetProvimuxUsageHooks(&ProvimuxUsageHooks{
				Publish: func(_ context.Context, settled cliproxyexecutor.ProvimuxSettledUsage) {
					mu.Lock()
					published = append(published, settled)
					mu.Unlock()
				},
			})

			clientCtx, cancelClient := context.WithCancel(context.Background())
			defer cancelClient()

			m.RegisterExecutor(&customStreamMockExecutor{
				identifier: "codex",
				streamFn: func(attemptCtx context.Context, auth *Auth, _ cliproxyexecutor.Request, _ cliproxyexecutor.Options) (*cliproxyexecutor.StreamResult, error) {
					pubCtx := coreusage.WithExecutionRequestID(attemptCtx, tc.attemptID)
					lastCtx = pubCtx
					coreusage.PublishRecord(pubCtx, coreusage.Record{
						Provider:  "codex",
						Model:     model,
						AuthID:    auth.ID,
						RequestID: tc.attemptID,
						Failed:    true,
					})
					cancelClient()
					if tc.bootstrap {
						ch := make(chan cliproxyexecutor.StreamChunk)
						close(ch)
						return &cliproxyexecutor.StreamResult{
							Headers: http.Header{"Content-Type": []string{"text/event-stream"}},
							Chunks:  ch,
						}, nil
					}
					return nil, errors.New("upstream aborted before handoff")
				},
			})

			_, err := m.ExecuteStream(clientCtx, []string{"codex"}, cliproxyexecutor.Request{Model: model}, cliproxyexecutor.Options{Stream: true})
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("ExecuteStream err = %v, want context.Canceled", err)
			}

			// A late callback on the canceled attempt context must not publish a second receipt.
			if lastCtx != nil {
				coreusage.PublishRecord(lastCtx, coreusage.Record{
					Provider:  "codex",
					Model:     model,
					AuthID:    tc.authID,
					RequestID: tc.attemptID,
					Failed:    true,
				})
			}

			mu.Lock()
			defer mu.Unlock()
			if len(published) != 1 {
				t.Fatalf("published receipts = %d, want 1", len(published))
			}
			got := published[0]
			if !got.Primary || got.Confirmed || !got.Record.Failed {
				t.Fatalf("receipt flags = (primary=%v, confirmed=%v, failed=%v), want (true, false, true)", got.Primary, got.Confirmed, got.Record.Failed)
			}
			if got.AttemptID != tc.attemptID || got.Record.AuthID != tc.authID {
				t.Fatalf("receipt identity = (attempt=%q, auth=%q), want (%q, %q)", got.AttemptID, got.Record.AuthID, tc.attemptID, tc.authID)
			}
		})
	}
}
