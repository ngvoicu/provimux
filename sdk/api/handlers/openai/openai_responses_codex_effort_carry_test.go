package openai

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

type effortConversation struct {
	t        *testing.T
	g        *effortGateway
	conn     *websocket.Conn
	callback bool
	parents  []string
}

func newEffortConversation(t *testing.T, route effortGatewayOptions, transport string) *effortConversation {
	t.Helper()
	route.steering = transport == "duplex"
	g := newEffortGateway(t, route)
	c := &effortConversation{t: t, g: g}
	if transport == "execute" {
		t.Cleanup(func() { g.manager.CloseExecutionSession(t.Name()) })
	} else {
		c.conn = g.dial(t)
	}
	return c
}

func (c *effortConversation) turn(model, parent, baseline, update, prompt string) string {
	c.t.Helper()
	frame := effortProbe(model, parent, baseline, update, prompt)
	c.parents = append(c.parents, parent)
	if c.conn != nil {
		answer := effortTurn(c.t, c.conn, frame)
		if answer.kind != "response.completed" || answer.id == "" {
			c.t.Fatalf("turn %d: %s", len(c.parents), answer.raw)
		}
		return answer.id
	}
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()
	opts := executor.Options{
		SourceFormat:    translator.FormatOpenAIResponse,
		OriginalRequest: frame,
		Headers:         effortPiHeaders,
		Metadata:        map[string]any{executor.ExecutionSessionMetadataKey: c.t.Name()},
	}
	if c.callback {
		opts.RequestAfterAuthInterceptor = func(_ context.Context, req executor.RequestAfterAuthInterceptRequest) executor.RequestAfterAuthInterceptResponse {
			doc := ojson.NewDoc(req.Body)
			if doc.Get("input.0.content.0.text").String() != "root" {
				return executor.RequestAfterAuthInterceptResponse{}
			}
			_ = doc.SetRaw("input.-1", `{"type":"configuration_update","reasoning":{"effort":"medium"}}`)
			return executor.RequestAfterAuthInterceptResponse{Body: doc.Bytes()}
		}
	}
	reply, err := c.g.manager.Execute(executor.WithDownstreamWebsocket(ctx), []string{"codex"}, executor.Request{Model: model, Payload: frame}, opts)
	if err != nil {
		c.t.Fatal(err)
	}
	if id := ojson.GetBytes(reply.Payload, "id").String(); id != "" {
		return id
	}
	c.t.Fatalf("turn %d: no answer ID in %s", len(c.parents), reply.Payload)
	return ""
}

func (c *effortConversation) check(base, branch []string, allowed map[int]string, dials int) {
	c.t.Helper()
	wire := c.g.upstream.all()
	if len(wire) != len(c.parents) {
		c.t.Fatalf("got %d upstream writes, sent %d creates", len(wire), len(c.parents))
	}
	for i, r := range wire {
		if !r.websocket || r.previous != c.parents[i] {
			c.t.Errorf("turn %d: websocket %t, parent %q, want %q", i+1, r.websocket, r.previous, c.parents[i])
		}
	}
	c.g.upstream.mu.Lock()
	gotDials := c.g.upstream.dials
	c.g.upstream.mu.Unlock()
	if gotDials != dials {
		c.t.Errorf("got %d upstream dials, want %d", gotDials, dials)
	}
	want := branch
	if effortCaptureBase() {
		want = base
	}
	got := effortGot(wire)
	if !slices.Equal(got, want) {
		c.t.Errorf("upstream %v, want %v", got, want)
	}
	c.t.Logf("EFFORT %s: %v (%d writes, %d dials)", c.t.Name(), got, len(wire), gotDials)
	effortCheckWire(c.t, c.t.Name(), wire, func(i int) string { return allowed[i+1] })
}

func TestCodexEffortCarryRemovingRoutes(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, route := range effortRemovingRoutes {
		for _, path := range []string{"serial", "duplex", "execute"} {
			t.Run(route.route()+"/"+path, func(t *testing.T) {
				c := newEffortConversation(t, route, path)
				model := c.g.model
				a := c.turn(model, "", "low", "", "root")
				b := c.turn(model, a, "low", "high", "child")
				c.turn(model, b, "low", "", "grandchild")
				c.check([]string{"low", "high", "low"}, []string{"low", "high", "high"}, map[int]string{3: "effort"}, 1)
			})
		}
	}
}

func TestCodexEffortCarryBaselineAndHooks(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, route := range effortRemovingRoutes {
		t.Run(route.route(), func(t *testing.T) {
			t.Run("explicit-reset", func(t *testing.T) {
				c := newEffortConversation(t, route, "serial")
				model := c.g.model
				a := c.turn(model, "", "", "high", "root")
				b := c.turn(model, a, "low", "", "child")
				c.turn(model, b, "low", "", "grandchild")
				c.check([]string{"high", "low", "low"}, []string{"high", "low", "low"}, nil, 1)
			})
			t.Run("absent-then-reset", func(t *testing.T) {
				c := newEffortConversation(t, route, "serial")
				model := c.g.model
				a := c.turn(model, "", "low", "high", "root")
				b := c.turn(model, a, "", "", "child")
				d := c.turn(model, b, "medium", "", "grandchild")
				c.turn(model, d, "medium", "", "after reset")
				c.check([]string{"high", "(none)", "medium", "medium"}, []string{"high", "high", "medium", "medium"}, map[int]string{2: "effort"}, 1)
			})
			t.Run("root-callback", func(t *testing.T) {
				c := newEffortConversation(t, route, "execute")
				c.callback = true
				model := c.g.model
				a := c.turn(model, "", "low", "", "root")
				b := c.turn(model, a, "low", "", "child")
				c.turn(model, b, "low", "", "grandchild")
				c.check([]string{"medium", "low", "low"}, []string{"medium", "medium", "medium"}, map[int]string{2: "effort", 3: "effort"}, 1)
			})
			for _, transport := range []string{"serial", "duplex"} {
				t.Run("child-interceptor/"+transport, func(t *testing.T) {
					route.afterAuth = "child"
					c := newEffortConversation(t, route, transport)
					model := c.g.model
					a := c.turn(model, "", "low", "high", "root")
					b := c.turn(model, a, "low", "", "child")
					c.turn(model, b, "low", "", "grandchild")
					c.check([]string{"high", "medium", "low"}, []string{"high", "medium", "medium"}, map[int]string{3: "effort"}, 1)
				})
			}
		})
	}
}

func TestCodexEffortCarryModelAndPayloadRules(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, rule := range []string{"none", "rewrite", "filter"} {
		t.Run(rule, func(t *testing.T) {
			match := []config.PayloadModelRule{{Name: "effort-second-model", Match: []map[string]any{{"input.0.content.0.text": "child"}}, Exist: []string{"input.1.reasoning.effort"}}}
			route := effortGatewayOptions{mixedModels: true}
			want := []string{"high", "low+high", "low", "low"}
			levels := []string{"high", "high", "high", "high"}
			allowed := map[int]string{2: "item"}
			switch rule {
			case "rewrite":
				route.payload.Override = []config.PayloadRule{{Models: match, Params: map[string]any{"input.1.reasoning.effort": "medium"}}}
				want[1] = "low+medium"
				levels = []string{"high", "medium", "medium", "medium"}
			case "filter":
				route.payload.Filter = []config.PayloadFilterRule{{Models: match, Params: []string{"input.1"}}}
				want[1], want[2] = "low", "low+high"
				levels[1] = "low"
				allowed = map[int]string{3: "item"}
			}
			c := newEffortConversation(t, route, "serial")
			ids := []string{c.turn(c.g.model, "", "low", "high", "root")}
			for _, prompt := range []string{"child", "grandchild", "fourth"} {
				ids = append(ids, c.turn(c.g.secondModel, ids[len(ids)-1], "low", "", prompt))
			}
			c.check([]string{"high", "low", "low", "low"}, want, allowed, 1)

			// A native update is carried through the named answer, even if a
			// later create has only a request-level effort.
			held := map[string]string{}
			var effective []string
			for i, r := range c.g.upstream.all() {
				update := held[r.previous]
				if n := len(r.updates); n > 0 {
					update = r.updates[n-1]
				}
				held[ids[i]] = update
				if update == "" {
					update = r.effort
				}
				effective = append(effective, update)
			}
			if effortCaptureBase() {
				levels = []string{"high", "low", "low", "low"}
			}
			if !slices.Equal(effective, levels) {
				t.Errorf("effective levels %v, want %v", effective, levels)
			}
		})
	}
}

func TestCodexEffortCarryParentWindow(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, back := range []int{16, 17} {
		t.Run(fmt.Sprint(back), func(t *testing.T) {
			c := newEffortConversation(t, effortGatewayOptions{}, "serial")
			model := c.g.model
			root := c.turn(model, "", "low", "high", "root")
			base := []string{"high"}
			for i := 1; i < back; i++ {
				c.turn(model, "", "low", "", "another root")
				base = append(base, "low")
			}
			c.turn(model, root, "low", "", "old parent")
			base = append(base, "low")
			branch := slices.Clone(base)
			var allowed map[int]string
			if back == 16 {
				branch[back] = "high"
				allowed = map[int]string{back + 1: "effort"}
			}
			c.check(base, branch, allowed, 1)
		})
	}
}

func TestCodexEffortCarryTwoRootsAndSocketChange(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, transport := range []string{"serial", "duplex", "execute"} {
		t.Run(transport, func(t *testing.T) {
			c := newEffortConversation(t, effortGatewayOptions{}, transport)
			model := c.g.model
			a := c.turn(model, "", "low", "high", "one")
			b := c.turn(model, "", "low", "medium", "two")
			c.turn(model, a, "low", "", "child of one")
			c.turn(model, b, "low", "", "child of two")
			base, branch, dials := []string{"high", "medium", "low", "low"}, []string{"high", "medium", "high", "medium"}, 1
			if transport == "execute" {
				c.g.manager.CloseExecutionSession(t.Name())
				c.turn(model, a, "low", "", "stored answer on a new socket")
				base, branch, dials = append(base, "low"), append(branch, "low"), 2
			}
			c.check(base, branch, map[int]string{3: "effort", 4: "effort"}, dials)
		})
	}
}

func TestCodexEffortCarrySteerSuccessor(t *testing.T) {
	gin.SetMode(gin.TestMode)
	for _, steerUpdate := range []bool{false, true} {
		t.Run(fmt.Sprintf("first-update=%t", steerUpdate), func(t *testing.T) {
			c := newEffortConversation(t, effortGatewayOptions{siwc: true, updates: true, steerOn: map[int]bool{2: true}}, "duplex")
			model := c.g.model
			rootUpdate := "high"
			if steerUpdate {
				rootUpdate = ""
			}
			root := c.turn(model, "", "low", rootUpdate, "root")
			c.parents = append(c.parents, root)
			_ = c.conn.SetWriteDeadline(time.Now().Add(5 * time.Second))
			if err := c.conn.WriteMessage(websocket.TextMessage, effortProbe(model, root, "low", "", "child")); err != nil {
				t.Fatal(err)
			}
			_ = c.conn.SetReadDeadline(time.Now().Add(15 * time.Second))
			accepted := false
			for {
				_, msg, err := c.conn.ReadMessage()
				if err != nil {
					t.Fatal(err)
				}
				event := ojson.NewDoc(msg)
				kind, id := event.Get("type").String(), event.Get("response.id").String()
				if kind == "response.created" && id == "resp_a_2" {
					items := `{"type":"message","role":"user","content":[{"type":"input_text","text":"clarify"}]}`
					if steerUpdate {
						items += `,{"type":"configuration_update","reasoning":{"effort":"high"}}`
					}
					frame := fmt.Sprintf(`{"type":"response.steer","previous_response_id":%q,"input":[%s]}`, id, items)
					if err := c.conn.WriteMessage(websocket.TextMessage, []byte(frame)); err != nil {
						t.Fatal(err)
					}
				}
				if kind == "error" || kind == "response.failed" {
					t.Fatalf("steer: %s", msg)
				}
				if kind == "response.steer.accepted" {
					accepted = true
				}
				if kind == "response.completed" && id == "resp_a_2_successor" {
					c.turn(model, id, "low", "", "after successor")
					break
				}
			}
			steers := c.g.upstream.steered()
			if !accepted || len(steers) != 1 || len(steers[0].updates) != 0 || steers[0].effort != "" {
				t.Fatalf("expected one accepted stripped steer, got %v, accepted=%t", effortGot(steers), accepted)
			}
			effortCheckWire(t, t.Name()+"/steer", steers, func(int) string { return "" })
			base := []string{"high", "low", "low"}
			branch := []string{"high", "high", "high"}
			if steerUpdate {
				base[0], branch[0], branch[1] = "low", "low", "low"
			}
			c.check(base, branch, map[int]string{2: "effort", 3: "effort"}, 1)
		})
	}
}
