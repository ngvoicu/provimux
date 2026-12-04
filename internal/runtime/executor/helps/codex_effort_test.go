package helps

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

func TestCodexEffortHistoryWindow(t *testing.T) {
	var history CodexEffortHistory
	conn := new(websocket.Conn)
	history.Bind(conn)
	for i := 0; i <= codexEffortHistory; i++ {
		history.Record(conn, fmt.Sprint(i), CodexEffortTurn{update: CodexEffortUpdate{level: "high"}})
	}
	if history.parent(conn, "0", false, CodexEffortUpdate{}).update.HasEffort() || !history.parent(conn, "1", false, CodexEffortUpdate{}).update.HasEffort() {
		t.Fatal("expected to retain the newest 16 answers")
	}
	history.Record(conn, strings.Repeat("a", codexEffortIDLen+1), CodexEffortTurn{})
	if history.parent(conn, "1", false, CodexEffortUpdate{}).update.HasEffort() || history.parent(conn, "", true, CodexEffortUpdate{}).update.HasEffort() {
		t.Fatal("an unindexable ID still advances the window")
	}
}

func TestCodexEffortHistoryConnection(t *testing.T) {
	var history CodexEffortHistory
	a, b := new(websocket.Conn), new(websocket.Conn)
	update := CodexEffortTurn{update: CodexEffortUpdate{level: "high"}}
	history.Bind(a)
	history.Record(a, "answer", update)
	if history.parent(b, "answer", false, CodexEffortUpdate{}).update.HasEffort() {
		t.Fatal("another socket read the original record")
	}
	history.Bind(b)
	history.Record(b, "answer", update)
	history.Record(a, "late", update)
	if !history.parent(b, "answer", false, CodexEffortUpdate{}).update.HasEffort() || history.parent(a, "late", false, CodexEffortUpdate{}).update.HasEffort() {
		t.Fatal("late old-socket event changed the active history")
	}
	history.Bind(nil)
	if history.conn != nil || history.next != 0 || history.answers != [codexEffortHistory]codexEffortEntry{} {
		t.Fatal("disconnect retained answers")
	}
}

func TestCodexEffortFieldLength(t *testing.T) {
	var history CodexEffortHistory
	conn := new(websocket.Conn)
	history.Bind(conn)
	body := ojson.NewDocString(`{"input":[{"type":"configuration_update","reasoning":{"effort":"high"}},{"type":"configuration_update","reasoning":{"effort":"medium"}}]}`)
	if level, stated := codexEffortField(ojson.NewDocString(`{"effort":"` + strings.Repeat("Ⱥ", 22) + `"}`).Get("effort")); level != "" || !stated {
		t.Fatal("Unicode case conversion exceeded the byte limit")
	}
	long := strings.Repeat("x", codexEffortMaxLen+1)
	_ = body.Set("input.1.reasoning.effort", long)
	_ = body.Set("reasoning.effort", long)
	req := executor.Request{Payload: body.Bytes()}
	opts := executor.Options{SourceFormat: translator.FormatCodex}
	turn := history.Prepare(conn, &req, &opts, CodexEffortUpdate{})
	turn.Seal(body)
	history.Record(conn, "answer", turn)
	if turn.baseline != "" || turn.update.HasEffort() {
		t.Fatalf("oversized effort retained: %+v", turn)
	}
	_ = body.Set("input.1.reasoning.effort", long[1:])
	turn.Seal(body)
	if len(turn.update.level) != codexEffortMaxLen {
		t.Fatal("effort at the bound was discarded")
	}
}

func TestCodexEffortRestoresStringWithoutWritingIntoInputs(t *testing.T) {
	var history CodexEffortHistory
	conn := new(websocket.Conn)
	history.Bind(conn)
	history.Record(conn, "answer", CodexEffortTurn{baseline: "low", update: CodexEffortUpdate{level: "high"}})

	payload := make([]byte, 0, 512)
	payload = append(payload, `{"previous_response_id":"answer","input":"a \"quoted\" prompt","reasoning":{"effort":"low"}}`...)
	original := make([]byte, 0, 512)
	original = append(original, `{"input":"original prompt","metadata":{"fixture":true}}`...)
	prevPayload, prevOriginal := bytes.Clone(payload[:cap(payload)]), bytes.Clone(original[:cap(original)])
	req := executor.Request{Payload: payload}
	opts := executor.Options{SourceFormat: translator.FormatOpenAIResponse, OriginalRequest: original}
	turn := history.Prepare(conn, &req, &opts, CodexEffortUpdate{})
	if turn.NeedsRebuild(conn) || !turn.NeedsRebuild(new(websocket.Conn)) {
		t.Fatal("restored body lost its socket binding")
	}
	for i, body := range [][]byte{req.Payload, opts.OriginalRequest} {
		want := []string{`a "quoted" prompt`, "original prompt"}[i]
		doc := ojson.NewDoc(body)
		if doc.Get("input.0.role").String() != "user" || doc.Get("input.0.content.0.text").String() != want || doc.Get("input.1.reasoning.effort").String() != "high" {
			t.Errorf("restored input %d: %s", i, doc.Get("input").Raw)
		}
	}
	if !bytes.Equal(payload[:cap(payload)], prevPayload) || !bytes.Equal(original[:cap(original)], prevOriginal) || !ojson.GetBytes(opts.OriginalRequest, "metadata.fixture").Bool() {
		t.Fatal("restore changed a caller-owned slice or unrelated content")
	}
	req = executor.Request{Payload: payload}
	opts.OriginalRequest = []byte(`{"input":true}`)
	if got := history.Prepare(conn, &req, &opts, CodexEffortUpdate{}); got.restored || !bytes.Equal(req.Payload, payload) {
		t.Fatal("restore only edited one of the source copies")
	}
}

func TestCodexEffortSteerWindow(t *testing.T) {
	var window CodexSteerEfforts
	var submissions [32]uint64
	high := CodexEffortUpdate{level: "high"}
	for i := range submissions {
		submissions[i] = window.Remember(high)
	}
	for i, ticket := range submissions {
		update := window.Take(ticket)
		if got, want := update.HasEffort(), i >= len(submissions)-codexEffortHistory; got != want {
			t.Fatalf("submission %d retained = %t, want %t", i, got, want)
		}
		// Transfer an acknowledged effort to a fresh acceptance ticket.
		if accepted := window.Remember(update); accepted != 0 && window.Get(accepted) != high {
			t.Fatalf("acceptance %d did not retain the effort", i)
		}
	}
	stored := 0
	for _, entry := range window.entries {
		if entry.update.HasEffort() {
			stored++
			window.Take(entry.ticket)
		}
	}
	if stored != codexEffortHistory || window.entries != [codexEffortHistory]codexSteerEffort{} {
		t.Fatalf("got %d accepted efforts or failed to clear them", stored)
	}
}
