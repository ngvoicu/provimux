package cliproxy

import (
	"bytes"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/savings"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestProvimuxSavingsGatewayPinsDispatchAcrossRefresh(t *testing.T) {
	h := newSentHarness(t, "models:\n  published-lists: true\n")
	s := h.service
	var calls atomic.Int64
	var generation atomic.Int64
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
	base := time.Now().UTC().Truncate(time.Second).Add(-time.Hour)
	s.readingsRefresh.transport = readingsTestTransport(func(req *http.Request) (*http.Response, error) {
		calls.Add(1)
		version := generation.Load()
		snapshot := readings.Snapshot{ContractVersion: 2, DatasetVersion: fmt.Sprintf("gateway-%d", version),
			GeneratedAt: readings.Instant(base.Add(time.Duration(version) * time.Second).Format(time.RFC3339))}
		var body []byte
		var err error
		switch req.URL.Path {
		case "/api/v2/meta":
			body, err = json.Marshal(readings.Meta{Snapshot: snapshot, Directory: readings.Directory{Providers: []string{"anthropic"}, PIRoutes: []readings.PIWay{}}})
		case "/api/v2/readings/anthropic":
			shard := anthropic
			if version != 0 {
				shard = bytes.ReplaceAll(anthropic, []byte(`"input":8,"output":40`), []byte(`"input":18,"output":40`))
			}
			body, err = json.Marshal(readings.One[json.RawMessage]{Meta: snapshot, Data: shard})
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
	const model = "claude-fable-5-2"
	h.register(&coreauth.Auth{ID: "test-savings-actual-claude", Provider: "claude", Status: coreauth.StatusActive,
		Attributes: map[string]string{"auth_kind": "apikey", "api_key": "test-key-not-a-live-credential"}}, model)
	s.coreManager.SetRoundTripperProvider(copilotAccountTransport(func(*coreauth.Auth) http.RoundTripper {
		return readingsTestTransport(func(req *http.Request) (*http.Response, error) {
			raw, err := io.ReadAll(req.Body)
			if err != nil {
				return nil, err
			}
			_ = req.Body.Close()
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
	send := func(stream bool) {
		t.Helper()
		seen := calls.Load()
		answer := h.post("/v1/messages", fmt.Sprintf(`{"model":%q,"stream":%t,"max_tokens":20,"cache_control":{"type":"ephemeral"},"messages":[{"role":"user","content":"fixture"}]}`, model, stream), nil)
		if answer.status != 200 || !strings.Contains(answer.body, "provimux-test-answer") {
			t.Fatalf("Claude answer %d %q", answer.status, answer.body)
		}
		if calls.Load() != seen {
			t.Fatal("proxying the turn called the site")
		}
	}
	send(false)
	generation.Store(1)
	s.requestProvimuxReadings()
	waitReadings(t, s, func(c *readings.Catalog, st ProvimuxReadingsStatus) bool {
		return c != nil && c.Snapshot().DatasetVersion == "gateway-1" && !st.Refreshing
	})
	send(true)
	answer, err := savings.Query(t.Context(), savings.Request{Period: "today", Model: new(model)})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Totals.Requests != 2 || answer.Totals.Valuations.Charged.Total.KnownReceipts != 2 || len(answer.Models) != 2 || answer.Models[0].RowID == answer.Models[1].RowID {
		t.Fatalf("two pricing regimes: totals=%+v models=%+v", answer.Totals, answer.Models)
	}
	raw, err := json.Marshal(answer.Models)
	if err != nil || !bytes.Contains(raw, []byte(`"input":8`)) || !bytes.Contains(raw, []byte(`"input":18`)) {
		t.Fatalf("refresh revalued the first turn or missed the new rate: %v %s", err, raw)
	}
}
