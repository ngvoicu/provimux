package cliproxy

import (
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
)

func TestEntryHostsOnWire(t *testing.T) {
	for _, tc := range []struct {
		base, want string
	}{
		{"https://api.cerebras.ai", "cerebras"},
		{"https://api.deepseek.com", "deepseek"},
		{"https://api.fireworks.ai", "fireworks-ai"},
		{"https://api.groq.com", "groq"},
		{"https://api.mistral.ai", "mistral"},
		{"https://api.moonshot.ai", "moonshotai"},
		{"https://api.together.ai", "togetherai"},
		{"https://api.together.xyz", "togetherai"},
		{"https://openrouter.ai", "openrouter"},
		{"https://API.TOGETHER.AI", "togetherai"},
		{"https://Api.DeepSeeK.com", "deepseek"},
		{"https://apİ.together.ai", ""},
		{"https://api.deepseeK.com", ""},
		{"https://api.together.ai:443", "togetherai"},
		{"http://api.together.ai", ""},
		{"https://api.together.ai:8443", ""},
		{"https://user@api.together.ai", ""},
		{"https://api.z.ai", ""},
		{"https://generativelanguage.googleapis.com", ""},
		{"https://api.together.ai.example", ""},
	} {
		t.Run(tc.base, func(t *testing.T) {
			h := newSentHarness(t, strings.Replace(reviewRouter, "https://openrouter.ai", tc.base, 1))
			key := sentKeyFor(t, h, "review-public")
			want := tc.want
			if want != "" {
				want += "/lab/native"
			}
			forecast := provimuxExpectedEntry(h.service.coreManager, key, "review-public")
			wantForecast := want
			if strings.HasSuffix(tc.base, ":443") {
				wantForecast = "" // conservative forecast, default port accepted on the wire
			}
			if forecast != wantForecast {
				t.Errorf("forecast %q, want %q", forecast, wantForecast)
			}
			expectedURL, err := url.Parse(tc.base)
			if err != nil {
				t.Fatal(err)
			}
			h.stand.observe = func(req *http.Request, _ []byte, _ int) {
				if !strings.HasPrefix(req.URL.String(), expectedURL.String()+"/") {
					t.Errorf("unexpected final URL %s", req.URL)
				}
			}
			ans := h.post("/v1/chat/completions", chatBody("review-public", false, ""), nil)
			if ans.status != 200 || len(h.stand.answered()) != 1 || ans.get(logging.ProvimuxEntryHeader) != want {
				t.Fatalf("status %d, received %+v, entry %q, want %q", ans.status, h.stand.all(), ans.get(logging.ProvimuxEntryHeader), want)
			}
		})
	}
}

func TestEntryHostsFinalAuthorityAndSigner(t *testing.T) {
	t.Run("redirect", func(t *testing.T) {
		h := newSentHarness(t, reviewRouter)
		h.stand.status = func(r *http.Request, _ int) (int, http.Header) {
			if r.URL.Host == "openrouter.ai" {
				return http.StatusTemporaryRedirect, http.Header{"Location": {"https://api.together.ai" + r.URL.Path}}
			}
			return 0, nil
		}
		ans := h.post("/v1/chat/completions", chatBody("review-public", false, ""), nil)
		h.checkSent(ans, sentKeyFor(t, h, "review-public"), "api.together.ai", "togetherai/lab/native")
	})
	t.Run("both", func(t *testing.T) {
		cfg := strings.Replace(reviewRouter, "      models:", "      headers:\n        X-Api-Key: synthetic\n      models:", 1)
		h := newSentHarness(t, cfg)
		ans := h.post("/v1/chat/completions", chatBody("review-public", false, ""), nil)
		key := sentKeyFor(t, h, "review-public")
		if forecast := provimuxExpectedEntry(h.service.coreManager, key, "review-public"); forecast != "" {
			t.Errorf("ambiguous forecast %q", forecast)
		}
		got := h.checkSent(ans, key, "openrouter.ai", "")
		if got.Signer != "both" {
			t.Fatalf("fixture signer %q", got.Signer)
		}
	})
}
