package executor

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	core "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type effortRecorderPeer struct {
	t    *testing.T
	conn *websocket.Conn
}

func newEffortRecorderServer(t *testing.T, run func(effortRecorderPeer)) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := (&websocket.Upgrader{}).Upgrade(w, r, nil)
		if err != nil {
			t.Errorf("upstream upgrade: %v", err)
			return
		}
		defer func() { _ = conn.Close() }()
		run(effortRecorderPeer{t, conn})
		_, _, _ = conn.ReadMessage()
	}))
}

func (p effortRecorderPeer) read() []byte {
	p.t.Helper()
	_, body, err := p.conn.ReadMessage()
	if err != nil {
		p.t.Errorf("upstream read: %v", err)
	}
	return body
}

func (p effortRecorderPeer) send(event string) {
	p.t.Helper()
	if err := p.conn.WriteMessage(websocket.TextMessage, []byte(event)); err != nil {
		p.t.Errorf("upstream write: %v", err)
	}
}

func (p effortRecorderPeer) answer(id, parent string) {
	p.t.Helper()
	for _, kind := range []string{"created", "completed"} {
		p.send(fmt.Sprintf(`{"type":"response.%s","response":{"id":%q,"previous_response_id":%q,"output":[]}}`, kind, id, parent))
	}
}

func runEffortDuplexProbe(t *testing.T, auth *cliproxyauth.Auth, model, input string, react func(event *ojson.Doc, send func(string)) bool) {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	followups := make(chan core.WebsocketInput, 32)
	ctx = core.WithWebsocketInput(core.WithDownstreamWebsocket(ctx), followups)
	exec := NewCodexWebsocketsExecutor(&config.Config{Codex: config.CodexConfig{ResponseSteering: true}})
	exec.store = &codexWebsocketSessionStore{}
	defer exec.CloseExecutionSession(t.Name())
	opts := core.Options{SourceFormat: translator.FormatOpenAIResponse, Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}
	result, err := exec.ExecuteStream(ctx, auth, core.Request{Model: model, Payload: []byte(input)}, opts)
	if err != nil {
		t.Fatal(err)
	}
	defer func() {
		cancel()
		for range result.Chunks {
		}
	}()
	for chunk := range result.Chunks {
		if chunk.Err != nil {
			t.Fatal(chunk.Err)
		}
		if react(ojson.NewDoc(chunk.Payload), func(turn string) {
			followups <- core.WebsocketInput{Payload: []byte(turn)}
		}) {
			return
		}
	}
	t.Fatalf("duplex closed before the test completed: %v", ctx.Err())
}

func TestCodexEffortPendingSteerContinuesThroughToolResult(t *testing.T) {
	for _, boundary := range []string{"response.completed", "response.incomplete"} {
		for _, explicit := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/explicit=%t", boundary, explicit), func(t *testing.T) {
				want := "high"
				toolInput := `[{"type":"function_call_output","call_id":"c1","output":"ok"}]`
				if explicit {
					want = "medium"
					toolInput = `[{"type":"function_call_output","call_id":"c1","output":"ok"},{"type":"configuration_update","reasoning":{"effort":"medium"}}]`
				}
				server := newEffortRecorderServer(t, func(peer effortRecorderPeer) {
					if peer.read() == nil {
						return
					}
					peer.send(`{"type":"response.created","response":{"id":"root","output":[]}}`)
					steer := ojson.NewDoc(peer.read())
					if steer.Get("type").String() != "response.steer" || len(steer.Get("input").Array()) != 1 {
						t.Errorf("invalid SIWC steer wire body: %s", steer.Bytes())
					}
					peer.send(`{"type":"response.steer.accepted","steer":{"id":"s1","previous_response_id":"root"}}`)
					peer.send(fmt.Sprintf(`{"type":%q,"response":{"id":"root","incomplete_details":{"reason":"steered"},"output":[{"type":"function_call","call_id":"c1","name":"lookup","arguments":"{}"}]}}`, boundary))
					peer.send(`{"type":"response.steer.pending","steer":{"id":"s1","previous_response_id":"root"},"reason":"waiting_for_required_input","required_input":[{"type":"function_call_output","call_id":"c1","name":"lookup"}]}`)
					tool := ojson.NewDoc(peer.read())
					if tool.Get("reasoning.effort").String() != want || tool.Get("previous_response_id").String() != "root" ||
						tool.Get("input.0.call_id").String() != "c1" || len(tool.Get("input").Array()) != 1 {
						t.Errorf("tool-result create wanted %s: %s", want, tool.Bytes())
					}
					peer.answer("tool", "root")
					for _, next := range []struct{ id, parent, level string }{{"child", "tool", want}, {"sibling", "root", "low"}} {
						body := ojson.NewDoc(peer.read())
						if body.Get("reasoning.effort").String() != next.level || body.Get("previous_response_id").String() != next.parent {
							t.Errorf("%s wanted %s on parent %s: %s", next.id, next.level, next.parent, body.Bytes())
						}
						peer.answer(next.id, next.parent)
					}
				})
				t.Cleanup(server.Close)

				runEffortDuplexProbe(t, codexSIWCAuthForUpdateTest(server.URL), "gpt-6-astra", `{"model":"gpt-6-astra","reasoning":{"effort":"low"},"input":[]}`,
					func(event *ojson.Doc, send func(string)) bool {
						id := event.Get("response.id").String()
						switch event.Get("type").String() {
						case "response.created":
							if id == "root" {
								send(`{"type":"response.steer","previous_response_id":"root","input":[{"type":"message","role":"user","content":"clarify"},{"type":"configuration_update","reasoning":{"effort":"high"}}]}`)
							}
						case "response.steer.pending":
							send(`{"type":"response.create","previous_response_id":"root","reasoning":{"effort":"low"},"input":` + toolInput + `}`)
						case "response.completed":
							switch id {
							case "tool":
								send(`{"type":"response.create","previous_response_id":"tool","reasoning":{"effort":"low"},"input":[]}`)
							case "child":
								send(`{"type":"response.create","previous_response_id":"root","reasoning":{"effort":"low"},"input":[]}`)
							case "sibling":
								return true
							}
						}
						return false
					})
			})
		}
	}
}

func TestCodexEffortThirtyTwoOutstandingSteersKeepAcknowledgements(t *testing.T) {
	const count = 32
	server := newEffortRecorderServer(t, func(peer effortRecorderPeer) {
		if peer.read() == nil {
			return
		}
		peer.send(`{"type":"response.created","response":{"id":"root","output":[]}}`)
		for i := range count {
			body := ojson.NewDoc(peer.read())
			if body.Get("type").String() != "response.steer" || body.Get("event_id").String() != fmt.Sprintf("event%d", i) {
				t.Errorf("steer %d did not arrive before acknowledgements: %s", i, body.Bytes())
				return
			}
		}
		for i := range count {
			peer.send(fmt.Sprintf(`{"type":"response.steer.accepted","steer":{"id":"s%d","previous_response_id":"root"}}`, i))
		}
		peer.send(`{"type":"response.incomplete","response":{"id":"root","incomplete_details":{"reason":"steered"},"output":[]}}`)
		peer.answer("successor", "root")
		next := ojson.NewDoc(peer.read())
		if next.Get("previous_response_id").String() != "successor" || next.Get("reasoning.effort").String() != "high" {
			t.Errorf("child did not keep the latest steer: %s", next.Bytes())
		}
		peer.answer("child", "successor")
	})
	t.Cleanup(server.Close)

	ack := make(map[string]bool)
	runEffortDuplexProbe(t, codexSIWCAuthForUpdateTest(server.URL), "gpt-6-astra", `{"model":"gpt-6-astra","reasoning":{"effort":"low"},"input":[]}`,
		func(event *ojson.Doc, send func(string)) bool {
			switch event.Get("type").String() {
			case "response.created":
				if event.Get("response.id").String() == "root" {
					for i := range count {
						level := "medium"
						if i == count-1 {
							level = "high"
						}
						send(fmt.Sprintf(`{"type":"response.steer","event_id":"event%d","previous_response_id":"root","input":[{"type":"message","role":"user","content":"clarify"},{"type":"configuration_update","reasoning":{"effort":%q}}]}`, i, level))
					}
				}
			case "response.steer.accepted":
				ack[event.Get("steer.id").String()] = true
			case "response.completed":
				switch event.Get("response.id").String() {
				case "successor":
					send(`{"type":"response.create","previous_response_id":"successor","reasoning":{"effort":"low"},"input":[]}`)
				case "child":
					return true
				}
			}
			return false
		})
	for i := range count {
		if !ack[fmt.Sprintf("s%d", i)] {
			t.Errorf("missing acknowledgement %d of %d", i+1, count)
		}
	}
}

func TestCodexEffortAcceptedSteerSurvivesRejectedBurst(t *testing.T) {
	for _, rejected := range []int{16, 31} {
		t.Run(fmt.Sprintf("rejected=%d", rejected), func(t *testing.T) {
			const steer = `{"type":"response.steer","event_id":"event%d","previous_response_id":"root","input":[{"type":"message","role":"user","content":"clarify"},{"type":"configuration_update","reasoning":{"effort":%q}}]}`
			server := newEffortRecorderServer(t, func(peer effortRecorderPeer) {
				if peer.read() == nil {
					return
				}
				peer.send(`{"type":"response.created","response":{"id":"root","output":[]}}`)
				for i := 0; i <= rejected; i++ {
					body := ojson.NewDoc(peer.read())
					if body.Get("type").String() != "response.steer" || body.Get("event_id").String() != fmt.Sprintf("event%d", i) {
						t.Errorf("unexpected steer %d: %s", i, body.Bytes())
						return
					}
					if i == 0 {
						peer.send(`{"type":"response.steer.accepted","steer":{"id":"s0","previous_response_id":"root"}}`)
					}
				}
				for i := 1; i <= rejected; i++ {
					peer.send(fmt.Sprintf(`{"type":"response.steer.failed","steer":{"id":"s%d","previous_response_id":"root"},"error":{"code":"invalid_input","message":"steer failed"}}`, i))
				}
				peer.send(`{"type":"response.incomplete","response":{"id":"root","incomplete_details":{"reason":"steered"},"output":[]}}`)
				peer.answer("successor", "root")
				// The child reads the effort recorded for the automatic successor.
				child := ojson.NewDoc(peer.read())
				if child.Get("type").String() != "response.create" || child.Get("previous_response_id").String() != "successor" || child.Get("reasoning.effort").String() != "high" {
					t.Errorf("child did not inherit high from the automatic successor: %s", child.Bytes())
				}
				peer.answer("child", "successor")
			})
			t.Cleanup(server.Close)

			acks := make(map[string]string)
			runEffortDuplexProbe(t, codexSIWCAuthForUpdateTest(server.URL), "gpt-6-astra", `{"model":"gpt-6-astra","reasoning":{"effort":"low"},"input":[]}`,
				func(event *ojson.Doc, send func(string)) bool {
					kind := event.Get("type").String()
					switch kind {
					case "response.created":
						if event.Get("response.id").String() == "root" {
							send(fmt.Sprintf(steer, 0, "high"))
						}
					case "response.steer.accepted", "response.steer.failed":
						id := event.Get("steer.id").String()
						if previous, duplicate := acks[id]; duplicate {
							t.Fatalf("duplicate steer acknowledgement for %s: %s then %s", id, previous, kind)
						}
						acks[id] = kind
						if id == "s0" && kind == "response.steer.accepted" {
							for i := 1; i <= rejected; i++ {
								send(fmt.Sprintf(steer, i, "medium"))
							}
						}
					case "response.completed":
						switch event.Get("response.id").String() {
						case "successor":
							send(`{"type":"response.create","previous_response_id":"successor","reasoning":{"effort":"low"},"input":[]}`)
						case "child":
							return true
						}
					}
					return false
				})
			if len(acks) != rejected+1 || acks["s0"] != "response.steer.accepted" {
				t.Errorf("wanted %d acknowledgements with s0 accepted, got %v", rejected+1, acks)
			}
			for i := 1; i <= rejected; i++ {
				id := fmt.Sprintf("s%d", i)
				if kind := acks[id]; kind != "response.steer.failed" {
					t.Errorf("wanted %s to fail, got %q", id, kind)
				}
			}
		})
	}
}

func TestCodexEffortDuplexCapabilityChangeSendsOriginal(t *testing.T) {
	for _, forwarding := range []bool{false, true} {
		t.Run(fmt.Sprintf("forwarding=%t", forwarding), func(t *testing.T) {
			const model = "gpt-6-effort-duplex-switch"
			reg := registry.GetGlobalRegistry()
			setModel := func(tight bool) {
				levels := []string{"low", "medium", "high", "xhigh"}
				if tight {
					levels = levels[:3]
				}
				reg.RegisterClient(t.Name(), "codex", []*registry.ModelInfo{{
					ID: model, OwnedBy: "openai", Type: "openai", Thinking: &registry.ThinkingSupport{Levels: levels},
					SupportConfigurationUpdate: forwarding && tight,
				}})
			}
			t.Cleanup(func() { reg.UnregisterClient(t.Name()) })
			record := func(withUpdate bool) []byte {
				t.Helper()
				setModel(false)
				childWire := make(chan []byte, 1)
				server := newEffortRecorderServer(t, func(peer effortRecorderPeer) {
					root := ojson.NewDoc(peer.read())
					want := "low"
					if withUpdate {
						want = "xhigh"
					}
					if root.Get("reasoning.effort").String() != want || len(root.Get("input").Array()) != 0 {
						t.Errorf("root should send %s without an update item: %s", want, root.Bytes())
					}
					peer.answer("root", "")
					childWire <- peer.read()
					peer.answer("child", "root")
					next := ojson.NewDoc(peer.read())
					if next.Get("reasoning.effort").String() != "low" {
						t.Errorf("child retained rejected effort: %s", next.Bytes())
					}
					peer.answer("grandchild", "child")
				})
				t.Cleanup(server.Close)
				auth := &cliproxyauth.Auth{ID: t.Name(), Provider: "codex", Attributes: map[string]string{"base_url": server.URL, "auth_kind": "oauth"},
					Metadata: map[string]any{"access_token": "fixture"}}
				input := `{"model":"gpt-6-effort-duplex-switch","reasoning":{"effort":"low"},"input":[]}`
				if withUpdate {
					input = `{"model":"gpt-6-effort-duplex-switch","reasoning":{"effort":"low"},"input":[{"type":"configuration_update","reasoning":{"effort":"xhigh"}}]}`
				}
				runEffortDuplexProbe(t, auth, model, input, func(event *ojson.Doc, send func(string)) bool {
					if event.Get("type").String() != "response.completed" {
						return false
					}
					switch event.Get("response.id").String() {
					case "root":
						// A live duplex socket keeps its model name. Refresh its
						// registry capabilities to exercise the destination check.
						setModel(true)
						send(`{"type":"response.create","previous_response_id":"root","reasoning":{"effort":"low"},"input":[]}`)
					case "child":
						setModel(false)
						send(`{"type":"response.create","previous_response_id":"child","reasoning":{"effort":"low"},"input":[]}`)
					case "grandchild":
						return true
					}
					return false
				})
				return <-childWire
			}
			original, restored := record(false), record(true)
			if ojson.GetBytes(restored, "reasoning.effort").String() != "low" || !bytes.Equal(original, restored) {
				t.Fatalf("destination got %s, original was %s", restored, original)
			}
		})
	}
}

type effortObserverOverlapHook struct {
	childPrepared chan struct{}
}

func (h effortObserverOverlapHook) NormalizeRequest(_ context.Context, _, _ translator.Format, _ string, body []byte, _ bool) []byte {
	if ojson.GetBytes(body, "previous_response_id").String() == "root" {
		select {
		case h.childPrepared <- struct{}{}:
		default:
		}
	}
	return body
}

func (effortObserverOverlapHook) TranslateRequest(context.Context, translator.Format, translator.Format, string, []byte, bool) ([]byte, bool) {
	return nil, false
}

func (effortObserverOverlapHook) NormalizeResponseBefore(_ context.Context, _, _ translator.Format, _ string, _, _, body []byte, _ bool) []byte {
	return body
}

func (effortObserverOverlapHook) TranslateResponse(context.Context, translator.Format, translator.Format, string, []byte, []byte, []byte, bool) ([]byte, bool) {
	return nil, false
}

func (effortObserverOverlapHook) NormalizeResponseAfter(_ context.Context, _, _ translator.Format, _ string, _, _, body []byte, _ bool) []byte {
	return body
}

func TestCodexEffortPublishedParentCanContinue(t *testing.T) {
	wire := make(chan []byte, 2)
	server := newEffortRecorderServer(t, func(peer effortRecorderPeer) {
		wire <- peer.read()
		peer.answer("root", "")
		wire <- peer.read()
		peer.answer("child", "root")
	})
	t.Cleanup(server.Close)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	exec := NewCodexWebsocketsExecutor(&config.Config{})
	exec.store = &codexWebsocketSessionStore{}
	defer exec.CloseExecutionSession(t.Name())
	auth := codexSIWCAuthForUpdateTest(server.URL)
	opts := core.Options{SourceFormat: translator.FormatOpenAIResponse, Metadata: map[string]any{core.ExecutionSessionMetadataKey: t.Name()}}

	hook := effortObserverOverlapHook{childPrepared: make(chan struct{}, 1)}
	translator.SetPluginHooks(hook)
	defer translator.SetPluginHooks(nil)
	created := make(chan string, 1)
	rootOpts := opts
	rootOpts.WebSocketResponseObserver = func(_ context.Context, event core.WebSocketResponseEvent) {
		if event.EventType == "response.created" {
			created <- ojson.GetBytes(event.Payload, "response.id").String()
			// Hold the observer until the child's history lookup and translation
			// have started. Both responses must still complete on this socket.
			select {
			case <-hook.childPrepared:
			case <-ctx.Done():
				t.Errorf("child never reached translation: %v", ctx.Err())
			}
		}
	}
	send := func(body string, requestOpts core.Options) error {
		_, err := exec.Execute(ctx, auth, core.Request{Model: "gpt-6-astra", Payload: []byte(body)}, requestOpts)
		return err
	}
	rootDone := make(chan error, 1)
	go func() {
		rootDone <- send(`{"model":"gpt-6-astra","reasoning":{"effort":"low"},"input":[{"type":"configuration_update","reasoning":{"effort":"high"}}]}`, rootOpts)
	}()

	var parent string
	select {
	case parent = <-created:
	case errRoot := <-rootDone:
		t.Fatalf("root ended before publishing its ID: %v", errRoot)
	case <-ctx.Done():
		t.Fatal(ctx.Err())
	}
	errChild := send(fmt.Sprintf(`{"model":"gpt-6-astra","previous_response_id":%q,"reasoning":{"effort":"low"},"input":"next"}`, parent), opts)
	if errRoot := <-rootDone; errRoot != nil || errChild != nil {
		t.Fatalf("root error %v, child error %v", errRoot, errChild)
	}
	for i := range 2 {
		if got := ojson.GetBytes(<-wire, "reasoning.effort").String(); got != "high" {
			t.Errorf("wire turn %d reported %q, want high", i+1, got)
		}
	}
}
