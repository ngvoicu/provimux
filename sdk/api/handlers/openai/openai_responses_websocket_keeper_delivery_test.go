package openai

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/interfaces"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

// The keeper ends a websocket turn as a success only once its answer reached
// the client. The forwarder reports a terminal as delivered right after
// writing it, so a client that leaves before the upstream stream ends still
// counts as served. A terminal held behind the protocol-3 receipt is not
// delivered until it is written.
func TestForwardResponsesWebsocketReportsDeliveredTerminal(t *testing.T) {
	const incomplete = `{"type":"response.incomplete","response":{"id":"resp-1","object":"response","status":"incomplete","incomplete_details":{"reason":"max_output_tokens"},"output":[]}}`
	const completed = `{"type":"response.completed","response":{"id":"resp-1","object":"response","status":"completed","output":[]}}`
	for name, tc := range map[string]struct {
		terminal   string
		negotiated bool
		// endStream closes the upstream stream after the terminal; otherwise the
		// client leaves while the stream is still open.
		endStream     bool
		wantDelivered int
		wantForwarded bool
	}{
		"capped answer, client leaves":                     {terminal: incomplete, wantDelivered: 1, wantForwarded: true},
		"answer the stream cannot complete, client leaves": {terminal: completed, wantDelivered: 1, wantForwarded: true},
		"held answer, client leaves":                       {terminal: completed, negotiated: true},
		"held answer, stream ends":                         {terminal: completed, negotiated: true, endStream: true, wantDelivered: 1, wantForwarded: true},
	} {
		t.Run(name, func(t *testing.T) {
			testForwardResponsesWebsocketDeliveredTerminal(t, tc.terminal, tc.negotiated, tc.endStream, tc.wantDelivered, tc.wantForwarded)
		})
	}
}

func testForwardResponsesWebsocketDeliveredTerminal(t *testing.T, terminal string, negotiated, endStream bool, wantDelivered int, wantForwarded bool) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	data := make(chan []byte, 1)
	errCh := make(chan *interfaces.ErrorMessage)
	data <- []byte(terminal)
	seen := make(chan struct{}, 1)
	type outcome struct {
		terminals, delivered int
		errForward           error
	}
	done := make(chan outcome, 1)
	requestCtx, leave := context.WithCancel(context.Background())
	defer leave()
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, errUpgrade := responsesWebsocketUpgrader.Upgrade(w, r, nil)
		if errUpgrade != nil {
			t.Error(errUpgrade)
			return
		}
		defer func() { _ = conn.Close() }()
		ctx, _ := gin.CreateTestContext(httptest.NewRecorder())
		ctx.Request = r.WithContext(requestCtx)
		var got outcome
		h := NewOpenAIResponsesAPIHandler(handlers.NewBaseAPIHandlers(nil, nil))
		_, _, _, _, got.errForward = h.forwardResponsesWebsocket(ctx, newResponsesWebsocketWriter(conn), func(...any) {}, data, errCh,
			newInMemoryWebsocketTimelineLog(), "session-1", responsesWebsocketForwardOptions{
				canComplete: func() bool { return false },
				provimuxForwardOptions: provimuxForwardOptions{
					provimuxNegotiated: negotiated,
					provimuxCtx:        context.Background(),
					authStatement:      func() (statement logging.AuthStatement) { return statement },
					onTerminal: func() {
						got.terminals++
						seen <- struct{}{}
					},
					onTerminalDelivered: func(bool) { got.delivered++ },
				},
			})
		done <- got
	}))
	defer server.Close()
	conn, _, errDial := websocket.DefaultDialer.Dial("ws"+strings.TrimPrefix(server.URL, "http"), nil)
	if errDial != nil {
		t.Fatal(errDial)
	}
	defer func() { _ = conn.Close() }()

	select {
	case <-seen:
	case <-time.After(3 * time.Second):
		t.Fatal("the forwarder never saw the terminal")
	}
	forwarded := false
	if endStream {
		close(data)
		close(errCh)
	}
	if wantForwarded {
		_ = conn.SetReadDeadline(time.Now().Add(3 * time.Second))
		_, payload, errRead := conn.ReadMessage()
		if errRead != nil {
			t.Fatalf("read the terminal: %v", errRead)
		}
		forwarded = ojson.GetBytesNoCopy(payload, "type").String() == ojson.Parse(terminal).Get("type").String()
	}
	// The client leaves: its socket's context ends.
	leave()
	var got outcome
	select {
	case got = <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("the forwarder did not return after the client left")
	}
	if !endStream {
		close(data)
		close(errCh)
		if got.errForward == nil {
			t.Fatal("the forwarder returned no error for a client that left mid-stream")
		}
	}
	if forwarded != wantForwarded || got.terminals != 1 || got.delivered != wantDelivered {
		t.Fatalf("forwarded=%v terminals=%d delivered=%d, want forwarded=%v terminals=1 delivered=%d",
			forwarded, got.terminals, got.delivered, wantForwarded, wantDelivered)
	}
}
