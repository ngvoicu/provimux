package openai

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/MoeForge/moego/json"
	"github.com/MoeForge/moego/ojson"
	"github.com/MoeForge/moego/regexp"
	"github.com/gin-gonic/gin"
	"github.com/gorilla/websocket"
)

// Captured client frames, replayed through the gateway: Pi 1.6.0 and 1.7.0, their request as built and with
// pi-provimux's rule (an update naming the effort in force after each prompt that no update follows, while it differs
// from the request-level one), and three other clients. 15 cases each: plain, a system-only turn, an empty reply, a
// lost socket, a tool loop, an empty first reply, a client that sends no update, each with its reverse, and no change.
//
// On a route that removes updates the upstream gets no update and the chosen effort at the request level, on every
// turn, and the client's previous_response_id. On the ordinary route with a model that takes updates it gets the
// request-level effort and every update as the client sent them, in place. Over SSE, with the plugin's frames, on the
// ordinary route with updates, and for a client that never sends an update, the upstream gets exactly the bytes it
// got from the gateway without the effort chain (testdata/codex-effort-upstream-base.txt, written by this test on
// the commit below it).

// Each fixture is named by its SHA-256, so a changed client shape shows as a changed fixture.
var effortFixtures = map[string]string{
	"codex-effort-frames.json":         "d463bff42791b7d79205fd25579b0a42ca3b532459757080bf801a070e098f6f",
	"codex-effort-frames-plugin.json":  "da3664925c8a87cb8fcbf4d7971009cd5bd4866faa2fa523538e5fd6a184f39a",
	"codex-effort-frames-clients.json": "2c89f5609b4bc5975099ec39122f1ed91808e5a7630205028829690a5b1f4bd1",
}

const effortBaseDigests = "testdata/codex-effort-upstream-base.txt"

type effortSample struct {
	Connection   int
	Frame, Reply json.RawMessage
	// Headers are the client's, where they are not Pi's.
	Headers map[string][]string `json:",omitempty"`
}

type effortCorpus struct {
	// Native names the clients the gateway knows by their User-Agent as Codex's own: never on the second sign-in
	// route.
	Native map[string]bool
	Cases  map[string]struct {
		Requests []struct{ Effort string }
		// AsSentInFull judges each turn by what the same conversation sent in full (SSE) reaches the upstream
		// with, where the model's own rules decide what the chosen effort becomes.
		AsSentInFull bool
	}
	Frames map[string]map[string]map[string]map[string][]effortSample
}

func effortLoad(t *testing.T, name string) effortCorpus {
	t.Helper()
	raw, errRead := os.ReadFile("testdata/" + name)
	if errRead != nil {
		t.Fatal(errRead)
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); got != effortFixtures[name] {
		t.Fatalf("testdata/%s has SHA-256 %s, the test names %s: the captured client shape changed", name, got, effortFixtures[name])
	}
	var c effortCorpus
	if errJSON := json.Unmarshal(raw, &c); errJSON != nil {
		t.Fatal(errJSON)
	}
	return c
}

// effortReplies are the captured answers, as the upstream sends them.
func effortReplies(frames []effortSample) [][]string {
	var replies [][]string
	for _, fr := range frames {
		rd := ojson.NewDoc(fr.Reply)
		id, status := rd.Get("id").String(), rd.Get("status").String()
		_ = rd.Set("model", "effort-model")
		_ = rd.Set("object", "response")
		_ = rd.Set("usage", map[string]int{"input_tokens": 1, "output_tokens": 1, "total_tokens": 2})
		replies = append(replies, []string{
			fmt.Sprintf(`{"type":"response.created","response":{"id":%q,"status":"in_progress","output":[]}}`, id),
			fmt.Sprintf(`{"type":"response.%s","response":%s}`, status, rd.Bytes()),
		})
	}
	return replies
}

// The exact upstream bodies were recorded on v8.1.13-pmx.1. In capture mode
// the recorder still checks transport, parent, write counts and the base cases.
func effortCaptureBase() bool { return os.Getenv("PMX_EFFORT_CAPTURE_BASE") == "1" }

// Each turn pins its raw bytes, its bytes without the changed field or appended
// item, and its request-level effort. The capture prints one line per turn.
func effortCheckWire(t *testing.T, label string, received []effortReceived, allow func(int) string) {
	t.Helper()
	if effortCaptureBase() {
		for i, r := range received {
			t.Logf("EFFORT-BASE %s/%d %s %s %s", label, i+1, effortDigest([]effortReceived{r}), effortMaskedDigest(r, allow(i)), r.effort+"-")
		}
		return
	}
	pins, err := readEffortBasePins()
	if err != nil {
		t.Fatal(err)
	}
	same := 0
	for i, r := range received {
		key := fmt.Sprintf("%s/%d", label, i+1)
		pin := pins[key]
		if len(pin) == 0 {
			t.Errorf("%s: no base wire digest", key)
			continue
		}
		if effortDigest([]effortReceived{r}) == pin[0] {
			same++
			continue
		}
		change := allow(i)
		if change == "" || (change == "effort" && r.effort+"-" == pin[2]) || effortMaskedDigest(r, change) != pin[1] {
			t.Errorf("%s: upstream bytes differ from base outside the allowed %q change", key, change)
		}
	}
	t.Logf("EFFORT-WIRE %s: %d identical of %d", label, same, len(received))
}

var readEffortBasePins = sync.OnceValues(func() (map[string][]string, error) {
	file, err := os.Open(effortBaseDigests)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	pins := make(map[string][]string)
	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) == 4 && !strings.HasPrefix(fields[0], "#") {
			pins[fields[0]] = fields[1:]
		}
	}
	return pins, scanner.Err()
})

func effortMaskedDigest(r effortReceived, change string) string {
	doc := ojson.NewDoc(r.body)
	switch change {
	case "effort":
		_ = doc.Delete("reasoning.effort")
		if doc.Get("reasoning").Raw == "{}" {
			_ = doc.Delete("reasoning")
		}
	case "item":
		items := doc.Get("input").Array()
		if n := len(items); n > 0 && items[n-1].Get("type").String() == "configuration_update" {
			_ = doc.Delete(fmt.Sprintf("input.%d", n-1))
		}
	}
	r.body = doc.Bytes()
	return effortDigest([]effortReceived{r})
}

// effortReplay plays one conversation's frames through the gateway and checks every turn.
func effortReplay(t *testing.T, label string, frames []effortSample, chosen func(int) string, transport string, route effortGatewayOptions, native, normalizes, mustEqualBase bool) {
	t.Helper()
	o := route
	removes := route.removes()
	if native {
		// Codex's own client is never sent on the second sign-in route.
		removes = !route.updates
	}
	o.replies = effortReplies(frames)
	o.steering = transport == "steering"
	g := newEffortGateway(t, o)
	var conn *websocket.Conn
	last := 0
	var want []string
	for i, fr := range frames {
		doc := ojson.NewDoc(fr.Frame)
		_ = doc.Set("model", g.model)
		frame := doc.Bytes()
		if transport == "sse" {
			if fr.Headers != nil {
				g.turnOverSSE(t, frame, fr.Headers)
			} else {
				g.turnOverSSE(t, frame)
			}
		} else {
			if conn == nil || last != fr.Connection {
				if conn != nil {
					_ = conn.Close()
				}
				if fr.Headers != nil {
					conn = g.dial(t, fr.Headers)
				} else {
					conn = g.dial(t)
				}
				last = fr.Connection
			}
			answer := effortTurn(t, conn, frame)
			if answer.kind == "error" || answer.kind == "response.failed" {
				t.Fatalf("turn %d: %s", i+1, answer.raw)
			}
			// The client's parent reaches the upstream unchanged. (A response.append names none: the handler decides
			// how it continues, as below the patch.)
			if sent := ojson.GetBytes(frame, "previous_response_id").String(); sent != "" {
				if seen := g.upstream.all(); len(seen) == i+1 && seen[i].previous != sent {
					t.Errorf("turn %d: previous_response_id %q upstream, %q sent", i+1, seen[i].previous, sent)
				}
			}
		}
		seen := g.upstream.all()
		if len(seen) != i+1 {
			t.Fatalf("turn %d: the upstream has %d requests", i+1, len(seen))
		}
		r := seen[i]
		want = append(want, chosen(i))
		if removes {
			if len(r.updates) > 0 {
				t.Errorf("turn %d: an update reached the upstream", i+1)
			}
			if r.effort != chosen(i) && !effortCaptureBase() {
				t.Errorf("turn %d: the upstream got %q, the user chose %q", i+1, r.effort, chosen(i))
			}
		} else if sent, got := effortShape(frame, normalizes), effortShape(r.body, normalizes); sent != got || r.effort != ojson.GetBytes(frame, "reasoning.effort").String() {
			t.Errorf("turn %d: the ordinary route changed the request: %s, sent %s", i+1, effortKinds(r.body), effortKinds(frame))
		}
	}
	got := effortGot(g.upstream.all())
	effortCheckWire(t, label, g.upstream.all(), func(int) string {
		if removes && !mustEqualBase {
			return "effort"
		}
		return ""
	})
	verdict := "RIGHT"
	if !removes {
		verdict = "forwarded as sent"
	}
	if t.Failed() {
		verdict = "WRONG"
	}
	t.Logf("EFFORT %s: chosen %v upstream %v => %s", label, want, got, verdict)
}

var effortLevels = regexp.MustCompile(`update\([a-z]*\)`)

// effortShape is the input's shape; where the model's rules normalize an update's level on the ordinary route (as
// below the patch), without the levels.
func effortShape(body []byte, withoutLevels bool) string {
	if withoutLevels {
		return effortLevels.ReplaceAllString(effortKinds(body), "update")
	}
	return effortKinds(body)
}

// effortSentInFull is each turn's effort at the upstream where the conversation is sent in full, over SSE.
func effortSentInFull(t *testing.T, frames []effortSample, route effortGatewayOptions) []string {
	t.Helper()
	o := route
	o.replies = effortReplies(frames)
	g := newEffortGateway(t, o)
	var out []string
	for _, fr := range frames {
		doc := ojson.NewDoc(fr.Frame)
		_ = doc.Set("model", g.model)
		g.turnOverSSE(t, doc.Bytes())
	}
	for _, r := range g.upstream.all() {
		out = append(out, r.effort)
	}
	return out
}

func effortSortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

// effortCorpusTest replays every conversation of a corpus on every route and transport.
func effortCorpusTest(t *testing.T, fixture string, mustEqualBase func(client string) bool) {
	gin.SetMode(gin.TestMode)
	c := effortLoad(t, fixture)
	for _, client := range effortSortedKeys(c.Frames) {
		for _, version := range effortSortedKeys(c.Frames[client]) {
			for _, name := range effortSortedKeys(c.Frames[client][version]) {
				byTransport := c.Frames[client][version][name]
				for _, transport := range []string{"websocket", "steering", "sse"} {
					source := transport
					if transport == "steering" {
						source = "websocket"
					}
					frames, ok := byTransport[source]
					if !ok {
						continue
					}
					for _, route := range effortRoutes {
						label := fmt.Sprintf("%s/%s/%s/%s/%s", client, version, name, transport, route.route())
						chosen := func(i int) string { return c.Cases[name].Requests[i].Effort }
						t.Run(label, func(t *testing.T) {
							if c.Cases[name].AsSentInFull {
								full := effortSentInFull(t, byTransport["sse"], route)
								chosen = func(i int) string { return full[i] }
							}
							effortReplay(t, label, frames, chosen, transport, route, c.Native[client], c.Cases[name].AsSentInFull, transport == "sse" || mustEqualBase(client))
						})
					}
				}
			}
		}
	}
}

// Pi's request as built: the fault this fixes, on the three routes that remove updates.
func TestCodexEffortPiFramesAsBuilt(t *testing.T) {
	effortCorpusTest(t, "codex-effort-frames.json", func(string) bool { return false })
}

// Pi with pi-provimux's rule: the chain never acts, and the upstream gets the same bytes as below the patch.
func TestCodexEffortPiFramesWithThePluginsRule(t *testing.T) {
	effortCorpusTest(t, "codex-effort-frames-plugin.json", func(string) bool { return true })
}

// Three other clients: Codex's own (0.173.0, captured against a local recorder), a client written from the provider's
// guide alone, and the control that only changes the request-level effort, whose upstream bytes are those below the
// patch on every route and which is never refused.
func TestCodexEffortOtherClientsFrames(t *testing.T) {
	effortCorpusTest(t, "codex-effort-frames-clients.json", func(client string) bool { return client == "control" })
}
