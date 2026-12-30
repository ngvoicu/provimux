package cliproxy

import (
	"bytes"
	"compress/gzip"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/savings"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// With Claude's opt-in request compression on, a /v1/messages turn above the threshold goes out gzip, and the
// answered-by reader still reads it: the answer names its entry and model, and Savings values the turn.
func TestProvimuxSavingsGatewayValuesCompressedClaudeTurns(t *testing.T) {
	h := newSentHarness(t, "models:\n  published-lists: true\nupstream:\n  claude:\n    upstream-request-compression: true\n")
	s := h.service
	fixture, err := os.ReadFile("../../internal/provimux/readings/testdata/examples.json")
	if err != nil {
		t.Fatal(err)
	}
	var shaped struct {
		Providers []json.RawMessage `json:"providers"`
	}
	if err := json.Unmarshal(fixture, &shaped); err != nil {
		t.Fatal(err)
	}
	var anthropic json.RawMessage
	for _, shard := range shaped.Providers {
		var head struct {
			Provider string `json:"provider"`
		}
		if err := json.Unmarshal(shard, &head); err != nil {
			t.Fatal(err)
		}
		if head.Provider == "anthropic" {
			anthropic = shard
			break
		}
	}
	snapshot := readings.Snapshot{ContractVersion: 3, DatasetVersion: "gateway-gzip",
		GeneratedAt: readings.Instant(time.Now().UTC().Truncate(time.Second).Add(-time.Hour).Format(time.RFC3339))}
	s.readingsRefresh.transport = readingsTestTransport(func(req *http.Request) (*http.Response, error) {
		var body []byte
		var err error
		switch req.URL.Path {
		case "/api/v3/meta":
			body, err = json.Marshal(readings.Meta{Snapshot: snapshot, Directory: readings.Directory{Providers: []string{"anthropic"}, PIRoutes: []readings.PIWay{}}})
		case "/api/v3/readings/anthropic":
			body, err = json.Marshal(readings.One[json.RawMessage]{Meta: snapshot, Data: anthropic})
		default:
			return nil, fmt.Errorf("unexpected catalog path: %s", req.URL.Path)
		}
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: 200, Body: io.NopCloser(bytes.NewReader(body))}, nil
	})
	s.startProvimuxReadings(t.Context(), s.currentConfig())
	t.Cleanup(s.stopProvimuxReadings)
	s.provimuxSavingsEntries()
	waitReadings(t, s, func(c *readings.Catalog, st ProvimuxReadingsStatus) bool { return c != nil && !st.Refreshing })
	savings.Start()
	const model = "claude-sonnet-5-5"
	h.register(&coreauth.Auth{ID: "test-savings-gzip-claude", Provider: "claude", Status: coreauth.StatusActive,
		Attributes: map[string]string{"auth_kind": "apikey", "api_key": "test-key-not-a-live-credential"}}, model)
	var mu sync.Mutex
	var encodings []string
	s.coreManager.SetRoundTripperProvider(copilotAccountTransport(func(*coreauth.Auth) http.RoundTripper {
		return readingsTestTransport(func(req *http.Request) (*http.Response, error) {
			raw, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			_ = req.Body.Close()
			encoding := req.Header.Get("Content-Encoding")
			mu.Lock()
			encodings = append(encodings, encoding)
			mu.Unlock()
			if encoding == "gzip" {
				reader, errGzip := gzip.NewReader(bytes.NewReader(raw))
				if errGzip != nil {
					return nil, errGzip
				}
				if raw, err = io.ReadAll(reader); err != nil {
					return nil, err
				}
			}
			response := standInAnswer(req, raw, model)
			body, err := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if err != nil {
				return nil, err
			}
			body = bytes.ReplaceAll(body, []byte(`"input_tokens":1`), []byte(`"input_tokens":10,"cache_creation_input_tokens":0,"speed":"standard"`))
			response.Body = io.NopCloser(bytes.NewReader(body))
			return response, nil
		})
	}))
	prompt := strings.Repeat("compressible user text ", 300)
	answer := h.post("/v1/messages", fmt.Sprintf(`{"model":%q,"max_tokens":20,"cache_control":{"type":"ephemeral"},"messages":[{"role":"user","content":%q}]}`, model, prompt), nil)
	if answer.status != 200 || !strings.Contains(answer.body, "provimux-test-answer") {
		t.Fatalf("Claude answer %d %q", answer.status, answer.body)
	}
	mu.Lock()
	sent := append([]string(nil), encodings...)
	mu.Unlock()
	if len(sent) != 1 || sent[0] != "gzip" {
		t.Fatalf("upstream Content-Encoding %q, want one gzip request", sent)
	}
	if answer.get("X-Provimux-Account") == "" || answer.get("X-Provimux-Entry") != "anthropic/"+model || answer.get("X-Provimux-Model") != model {
		t.Fatalf("compressed turn: account=%q entry=%q model=%q", answer.get("X-Provimux-Account"), answer.get("X-Provimux-Entry"), answer.get("X-Provimux-Model"))
	}
	valued, err := savings.Query(t.Context(), savings.Request{Period: "today", Model: new(model)})
	if err != nil {
		t.Fatal(err)
	}
	if valued.Totals.Requests != 1 || valued.Totals.Valuations.Charged.Total.KnownReceipts != 1 {
		t.Fatalf("compressed turn in Savings: totals=%+v models=%+v", valued.Totals, valued.Models)
	}
}
