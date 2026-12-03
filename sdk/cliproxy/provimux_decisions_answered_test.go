package cliproxy

import (
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/api"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/auth/copilot"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/origin"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

// Provimux: who answered (answered-by.md) on POST /v1/decisions (8.1.12). A Decisions answer names the account that
// produced it and, where the gateway read what the attempt sent, its entry, as a Responses answer of the same account
// does; a refused Decisions request names nobody.
func TestProvimuxDecisionsAnswerNamesItsAccountAndEntry(t *testing.T) {
	const native = "gpt-6-luna-decisions"
	const chat = "gpt-6-luna"
	defer origin.ShippedGatewayForTests(true)()
	coreauth.SetProvimuxMarkerKey([]byte("arbitrary-fixture-32-bytes-00000"))
	defer coreauth.SetProvimuxMarkerKey(nil)
	was := logging.SetProvimuxAnsweredBy(true)
	defer logging.SetProvimuxAnsweredBy(was)

	cfg := &config.Config{}
	cfg.APIKeys = []string{"cpa-test-key"}
	cfg.AuthDir = t.TempDir()
	m := coreauth.NewManager(nil, &coreauth.RoundRobinSelector{}, nil)
	m.SetConfig(cfg)
	s := &Service{cfg: cfg, coreManager: m}
	const host = "api.individual.githubcopilot.com"
	decisions := copilot.Model{ID: native, Endpoints: []string{copilot.Decisions}, Picker: new(false)}
	decisions.Capabilities.Type = "decisions"
	responses := copilot.Model{ID: chat, Endpoints: []string{copilot.Responses}}
	auth, err := m.Register(t.Context(), &coreauth.Auth{ID: "pmx-decisions-A", Provider: "copilot", Status: coreauth.StatusActive,
		Metadata:       map[string]any{"base_url": "https://" + host, "access_token": "fixture-A"},
		CopilotCatalog: copilot.NewCatalog([]copilot.Model{decisions, responses}, time.Now())})
	if err != nil || !s.refreshModelRegistrationForAuth(auth) {
		t.Fatalf("register: %v", err)
	}
	t.Cleanup(func() { GlobalModelRegistry().UnregisterClient(auth.ID) })
	refuse := false
	m.SetRoundTripperProvider(copilotAccountTransport(func(*coreauth.Auth) http.RoundTripper {
		return copilotCatalogTransport(func(req *http.Request) (*http.Response, error) {
			_, _ = io.ReadAll(req.Body)
			status, body := http.StatusOK, `{"model":"gpt-6-luna","answers":[]}`
			if req.URL.Path == copilot.Responses {
				body = `{"id":"resp_fixture","object":"response","model":"gpt-6-luna","output":[]}`
			} else if refuse {
				status, body = http.StatusBadRequest, `{"error":{"message":"refused"}}`
			}
			return &http.Response{StatusCode: status, Header: make(http.Header), Body: io.NopCloser(strings.NewReader(body)), Request: req}, nil
		})
	}))
	server := api.NewServer(cfg, m, access.NewManager(), filepath.Join(cfg.AuthDir, "config.yaml"))
	post := func(path, body string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodPost, path, strings.NewReader(body))
		req.Header.Set("Authorization", "Bearer cpa-test-key")
		req.Header.Set("Content-Type", "application/json")
		w := httptest.NewRecorder()
		server.Handler().ServeHTTP(w, req)
		return w
	}
	const ask = `{"model":"copilot/` + native + `","input":"urgent ticket","questions":[{"type":"predicate","name":"urgent","instructions":"Is it urgent?"}]}`

	w := post(copilot.Decisions, ask)
	account, entry := w.Header().Get(logging.ProvimuxAccountHeader), w.Header().Get(logging.ProvimuxEntryHeader)
	if w.Code != http.StatusOK || account == "" || w.Header().Get("X-CPA-Auth-Kind") == "" {
		t.Fatalf("Decisions: HTTP %d, account %q, kind %q", w.Code, account, w.Header().Get("X-CPA-Auth-Kind"))
	}
	if entry != "github-copilot/"+native {
		t.Fatalf("Decisions: entry %q, want github-copilot/%s", entry, native)
	}
	control := post("/v1/responses", `{"model":"copilot/`+chat+`","input":"hello"}`)
	if control.Code != http.StatusOK || control.Header().Get(logging.ProvimuxAccountHeader) != account ||
		control.Header().Get(logging.ProvimuxEntryHeader) != "github-copilot/"+chat {
		t.Fatalf("Responses control: HTTP %d, account %q (Decisions %q), entry %q", control.Code,
			control.Header().Get(logging.ProvimuxAccountHeader), account, control.Header().Get(logging.ProvimuxEntryHeader))
	}

	refuse = true
	if w := post(copilot.Decisions, ask); w.Code == http.StatusOK || w.Header().Get(logging.ProvimuxAccountHeader) != "" ||
		w.Header().Get(logging.ProvimuxEntryHeader) != "" || w.Header().Get("X-CPA-Auth-Kind") != "" {
		t.Fatalf("refused Decisions: HTTP %d, account %q, entry %q, kind %q", w.Code, w.Header().Get(logging.ProvimuxAccountHeader),
			w.Header().Get(logging.ProvimuxEntryHeader), w.Header().Get("X-CPA-Auth-Kind"))
	}
}
