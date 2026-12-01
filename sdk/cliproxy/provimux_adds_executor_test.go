package cliproxy

import (
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	moejson "github.com/MoeForge/moego/json"
)

// adds is the executors' own decision (resolveClaudeFingerprintPolicy, linked: provimuxClaudeCodeFingerprintTaken), so
// what the list states is what is sent. This also fails if the link and the executors' function ever part.
// The review's two cases: a Kimi login with the claude-code-cli fingerprint, asked in Claude's format; and a Claude
// login whose token is a configured Claude key's that has that fingerprint. Each lists {"cache.retention":"1h"} and
// sends the 1-hour ttl on an ordinary turn, streamed or not. Without the fingerprint, each lists {} and sends none.
func TestProvimuxAddsFollowTheExecutor(t *testing.T) {
	for _, c := range []struct {
		name, login, model string
		fingerprint        bool
	}{
		{"a Kimi login with the fingerprint", "kimi", "provimux-test-kimi", true},
		{"a Kimi login without it", "kimi", "provimux-test-kimi", false},
		{"a Claude login whose token is a fingerprinted key's", "claude", "provimux-test-claude-login", true},
		{"a Claude login whose token is no key's", "claude", "provimux-test-claude-login", false},
	} {
		t.Run(c.name, func(t *testing.T) {
			cfg := sentMatrixConfig
			if c.login == "claude" && c.fingerprint {
				cfg = strings.Replace(cfg, "api-key: sk-provimux-test-claude-key", "api-key: provimux-test-claude-token\n          fingerprint-profile: claude-code-cli", 1)
			}
			h := newSentHarness(t, cfg)
			account := sentLogins(t, h)[c.login]
			if c.login == "kimi" && c.fingerprint {
				account.Attributes["fingerprint_profile"] = "claude-code-cli"
				if _, err := h.service.coreManager.Update(t.Context(), account); err != nil {
					t.Fatal(err)
				}
			}
			var listed struct {
				Data []struct {
					ID       string `json:"id"`
					Accounts []struct {
						Provider string            `json:"provider"`
						Adds     map[string]string `json:"adds"`
					} `json:"accounts"`
				} `json:"data"`
			}
			request, _ := http.NewRequest(http.MethodGet, h.server.URL+"/v1/models?include=entries", nil)
			request.Header.Set("Authorization", "Bearer "+sentClientKey)
			response, err := h.server.Client().Do(request)
			if err != nil {
				t.Fatal(err)
			}
			body, _ := io.ReadAll(response.Body)
			_ = response.Body.Close()
			if response.StatusCode != http.StatusOK || moejson.Unmarshal(body, &listed) != nil {
				t.Fatalf("include=entries: %d %s", response.StatusCode, body)
			}
			var adds map[string]string
			found := false
			for _, model := range listed.Data {
				if model.ID != c.model {
					continue
				}
				for _, row := range model.Accounts {
					if row.Provider == c.login {
						adds, found = row.Adds, true
					}
				}
			}
			if !found || adds == nil {
				t.Fatalf("no %s row with adds for %s", c.login, c.model)
			}
			if states := adds["cache.retention"] == "1h"; states != c.fingerprint || (!c.fingerprint && len(adds) != 0) {
				t.Fatalf("adds %v, want the 1-hour cache: %v", adds, c.fingerprint)
			}
			var wire string
			reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
				body, _ := io.ReadAll(r.Body)
				_ = r.Body.Close()
				r.Body = io.NopCloser(strings.NewReader(string(body)))
				wire = string(body)
				return h.stand.RoundTrip(r)
			}))
			for _, stream := range []bool{false, true} {
				wire = ""
				answer := h.post("/v1/messages", fmt.Sprintf(`{"model":%q,"stream":%t,"max_tokens":20,"messages":[{"role":"user","content":"hello"}]}`, c.model, stream), nil)
				if answer.status != http.StatusOK || wire == "" {
					t.Fatalf("stream %v: HTTP %d, sent %q", stream, answer.status, wire)
				}
				if sent := strings.Contains(wire, `"ttl":"1h"`); sent != c.fingerprint {
					t.Fatalf("stream %v: the wire carries the 1-hour ttl: %v, adds states %v", stream, sent, adds)
				}
			}
		})
	}
}
