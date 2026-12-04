package helps

import (
	"strings"
	"sync"

	"github.com/MoeForge/moego/ojson"
	"github.com/gorilla/websocket"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const (
	codexEffortHistory = 16
	codexEffortMaxLen  = 64
	codexEffortIDLen   = 256
)

type codexEffortEntry struct {
	id   string
	turn CodexEffortTurn
}

// CodexEffortHistory holds the newest answer records for the bound upstream socket.
type CodexEffortHistory struct {
	mu      sync.Mutex
	conn    *websocket.Conn
	answers [codexEffortHistory]codexEffortEntry
	next    int
}

func (h *CodexEffortHistory) Bind(conn *websocket.Conn) {
	h.mu.Lock()
	defer h.mu.Unlock()
	if conn != h.conn {
		h.conn, h.answers, h.next = conn, [codexEffortHistory]codexEffortEntry{}, 0
	}
}

func (h *CodexEffortHistory) parent(conn *websocket.Conn, id string, implicitAppend bool, steer CodexEffortUpdate) CodexEffortTurn {
	if h == nil || conn == nil || (id == "" && !implicitAppend) {
		return CodexEffortTurn{}
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conn == conn {
		if id == "" {
			last := h.answers[(h.next+len(h.answers)-1)%len(h.answers)]
			if last.id != "" {
				return last.turn.WithSteer(steer)
			}
			return CodexEffortTurn{}
		}
		for _, answer := range h.answers {
			if answer.id == id {
				return answer.turn.WithSteer(steer)
			}
		}
	}
	return CodexEffortTurn{}
}

// CodexEffortTurn carries the update in force and the request-level effort it
// goes with. Inherited state belongs to the socket it was read from.
type CodexEffortTurn struct {
	baseline  string
	update    CodexEffortUpdate
	inherited *websocket.Conn
	restored  bool
}

// Prepare restores a missing update before translation. Both request copies
// receive the same edit, or both keep their original bytes.
func (h *CodexEffortHistory) Prepare(conn *websocket.Conn, req *executor.Request, opts *executor.Options, steer CodexEffortUpdate) CodexEffortTurn {
	if opts.SourceFormat != translator.FormatOpenAIResponse && opts.SourceFormat != translator.FormatCodex {
		return CodexEffortTurn{}
	}
	body := ojson.GetBytesNoCopy(req.Payload, "@this")
	baseline, stated := codexEffortField(body.Get("reasoning.effort"))
	update, own, _ := codexLastEffortUpdate(body.Get("input"))
	parent := h.parent(conn, strings.TrimSpace(body.Get("previous_response_id").String()), body.Get("type").String() == "response.append", steer)
	turn := CodexEffortTurn{baseline: baseline, update: CodexEffortUpdate{level: update}}
	if !stated {
		turn.baseline = parent.baseline
	}
	if own || parent.update.level == "" || (stated && (baseline == "" || baseline != parent.baseline)) {
		return turn
	}
	turn.update, turn.inherited = parent.update, conn
	if turn.update.held {
		return turn
	}
	payload, original := appendCodexEffort(req.Payload, parent.update.level), opts.OriginalRequest
	if len(original) > 0 {
		original = appendCodexEffort(original, parent.update.level)
	}
	if payload != nil && (original != nil || len(opts.OriginalRequest) == 0) {
		req.Payload, opts.OriginalRequest, turn.restored = payload, original, true
	}
	return turn
}

// ObserveNormalized records the normalizer's final choice of update, including
// deletion, before the thinking pipeline can promote and strip the item.
func (t *CodexEffortTurn) ObserveNormalized(doc *ojson.Doc, changed bool) {
	if changed {
		level, _, _ := codexLastEffortUpdate(doc.Get("input"))
		t.update = CodexEffortUpdate{level: level}
		if !t.restored {
			t.inherited = nil
		}
	}
}

// Restored reports whether preparation appended an inherited update.
func (t CodexEffortTurn) Restored() bool { return t.restored }

// Seal observes the final payload, including any operator rewrite.
func (t *CodexEffortTurn) Seal(doc *ojson.Doc) {
	level, stated, present := codexLastEffortUpdate(doc.Get("input"))
	if present {
		t.update.held = true
		if stated {
			t.update.level = level
			if !t.restored {
				t.inherited = nil
			}
		}
	}
}

// NeedsRebuild reports whether a body must be prepared again for a new socket.
func (t CodexEffortTurn) NeedsRebuild(conn *websocket.Conn) bool {
	return t.restored && t.inherited != conn
}

// Observe files the effort when the provider assigns the answer ID.
func (h *CodexEffortHistory) Observe(conn *websocket.Conn, turn CodexEffortTurn, event []byte) {
	if h != nil && ojson.GetBytesNoCopy(event, "type").String() == "response.created" {
		h.Record(conn, ojson.GetBytesNoCopy(event, "response.id").String(), turn)
	}
}

func (h *CodexEffortHistory) Record(conn *websocket.Conn, id string, turn CodexEffortTurn) {
	if conn == nil || id == "" {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.conn != conn {
		return
	}
	for _, answer := range h.answers {
		if answer.id == id {
			return
		}
	}
	if len(id) > codexEffortIDLen {
		// An answer we cannot index still advances the 16-answer window.
		id = ""
	}
	if turn.inherited != nil && turn.inherited != conn {
		turn.baseline, turn.update = "", CodexEffortUpdate{}
	}
	turn.inherited, turn.restored = nil, false
	h.answers[h.next] = codexEffortEntry{strings.Clone(id), turn}
	h.next = (h.next + 1) % len(h.answers)
}

type CodexEffortUpdate struct {
	level string
	held  bool
}

func (u CodexEffortUpdate) HasEffort() bool { return u.level != "" }

// CodexSteerEffort records what a steer stated and what it sent.
func CodexSteerEffort(raw []byte, final *ojson.Doc) CodexEffortUpdate {
	level, _, _ := codexLastEffortUpdate(ojson.GetBytesNoCopy(raw, "input"))
	turn := CodexEffortTurn{update: CodexEffortUpdate{level: level}}
	turn.Seal(final)
	return turn.update
}

func (t CodexEffortTurn) WithSteer(update CodexEffortUpdate) CodexEffortTurn {
	if update.HasEffort() {
		t.update = update
	}
	return t
}

func codexEffortField(field ojson.Result) (string, bool) {
	if field.Type != ojson.String {
		return "", false
	}
	trimmed := strings.TrimSpace(field.String())
	if len(trimmed) > codexEffortMaxLen {
		return "", true
	}
	level := strings.ToLower(trimmed)
	if len(level) > codexEffortMaxLen {
		return "", true
	}
	return strings.Clone(level), level != ""
}

// codexLastEffortUpdate follows the thinking pipeline's last nonempty effort
// rule. Keep presence separately because a final update item can lack a level.
func codexLastEffortUpdate(input ojson.Result) (level string, stated, present bool) {
	if input.IsArray() {
		input.ForEach(func(_, item ojson.Result) bool {
			if item.Get("type").String() == "configuration_update" {
				present = true
				if value, ok := codexEffortField(item.Get("reasoning.effort")); ok {
					level, stated = value, true
				}
			}
			return true
		})
	}
	return
}

func appendCodexEffort(body []byte, level string) []byte {
	if !ojson.ValidBytes(body) {
		return nil
	}
	doc := ojson.NewDoc(body)
	input := doc.Get("input")
	switch {
	case input.IsArray(), !input.Exists():
	case input.Type == ojson.String:
		message := ojson.NewDocString(`{"type":"message","role":"user","content":[{"type":"input_text","text":""}]}`)
		if message.Set("content.0.text", input.String()) != nil || doc.SetRaw("input", "["+message.String()+"]") != nil {
			return nil
		}
	default:
		return nil
	}
	item := ojson.NewDocString(`{"type":"configuration_update","reasoning":{"effort":""}}`)
	if item.Set("reasoning.effort", level) != nil || doc.SetRaw("input.-1", item.String()) != nil {
		return nil
	}
	return doc.Bytes()
}
