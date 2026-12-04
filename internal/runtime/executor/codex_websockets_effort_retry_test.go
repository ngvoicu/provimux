package executor

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexEffortRetryOnNewSocketUsesRequestLevel(t *testing.T) {
	for _, stream := range []bool{false, true} {
		t.Run(fmt.Sprintf("stream=%t", stream), func(t *testing.T) {
			wire := make(chan []byte, 3)
			upgrader := websocket.Upgrader{}
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := upgrader.Upgrade(w, r, nil)
				if err != nil {
					t.Errorf("upgrade: %v", err)
					return
				}
				defer conn.Close()
				for {
					_, body, err := conn.ReadMessage()
					if err != nil {
						return
					}
					wire <- body
					id := "root"
					if ojson.GetBytes(body, "previous_response_id").Exists() {
						id = "child"
					}
					for _, kind := range []string{"created", "completed"} {
						event := fmt.Sprintf(`{"type":"response.%s","response":{"id":%q,"model":"gpt-5.4","output":[]}}`, kind, id)
						if conn.WriteMessage(websocket.TextMessage, []byte(event)) != nil {
							return
						}
					}
				}
			}))
			t.Cleanup(server.Close)

			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			exec := NewCodexWebsocketsExecutor(&config.Config{})
			exec.store = &codexWebsocketSessionStore{}
			t.Cleanup(func() { exec.CloseExecutionSession(t.Name()) })
			auth := &cliproxyauth.Auth{
				ID: "effort-retry", Provider: "codex",
				Attributes: map[string]string{"base_url": server.URL, "auth_kind": "oauth"},
				Metadata:   map[string]any{"use_siwc": true, "siwc": map[string]any{"access_token": "fake-token", "client_id": "oaiapp_test"}},
			}
			opts := cliproxyexecutor.Options{
				SourceFormat: sdktranslator.FormatOpenAIResponse, Stream: stream,
				Metadata: map[string]any{cliproxyexecutor.ExecutionSessionMetadataKey: t.Name()},
			}
			send := func(body string) {
				t.Helper()
				req := cliproxyexecutor.Request{Model: "gpt-5.4", Payload: []byte(body)}
				if !stream {
					if _, err := exec.Execute(ctx, auth, req, opts); err != nil {
						t.Fatal(err)
					}
					return
				}
				reply, err := exec.ExecuteStream(ctx, auth, req, opts)
				if err != nil {
					t.Fatal(err)
				}
				for chunk := range reply.Chunks {
					if chunk.Err != nil {
						t.Fatal(chunk.Err)
					}
				}
			}
			send(`{"model":"gpt-5.4","reasoning":{"effort":"low"},"input":[{"type":"configuration_update","reasoning":{"effort":"high"}}]}`)
			root := <-wire
			if got := ojson.GetBytes(root, "reasoning.effort").String(); got != "high" {
				t.Fatalf("root update did not reach the stub as high: %s", root)
			}
			writes := 0
			var first *websocket.Conn
			testWebsocketWritePayloadHook = func(conn *websocket.Conn) {
				writes++
				if writes == 1 {
					first = conn
					_ = conn.SetWriteDeadline(time.Now().Add(-time.Second))
				} else if conn == first {
					t.Error("retry used the lost upstream socket")
				}
			}
			defer func() { testWebsocketWritePayloadHook = nil }()
			send(`{"model":"gpt-5.4","previous_response_id":"root","reasoning":{"effort":"low"},"input":"next"}`)
			child := <-wire
			if writes != 2 || len(wire) != 0 || ojson.GetBytes(child, "reasoning.effort").String() != "low" ||
				ojson.GetBytes(child, "previous_response_id").String() != "root" {
				t.Fatalf("retry must send one unchanged continuation on a new socket, got %d attempts and %s", writes, child)
			}
		})
	}
}
