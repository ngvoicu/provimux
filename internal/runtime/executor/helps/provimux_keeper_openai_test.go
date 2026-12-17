package helps

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
)

const keeperOpenAIBody = `{"model":"gpt-5.5","input":"hi","prompt_cache_key":"session-1","prompt_cache_options":{"ttl":"24h"},"service_tier":"priority"}`

func keeperOpenAIRequest(t *testing.T, target, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader([]byte(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer sk-fixture")
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestKeeperCodexRequestProve(t *testing.T) {
	info := KeeperCodexRequest{Secret: "sk-fixture", Body: []byte(keeperOpenAIBody)}
	wire := info.prove(keeperOpenAIRequest(t, "https://api.openai.com/v1/responses", keeperOpenAIBody))
	if wire == nil || wire.Model != "gpt-5.5" || wire.Signer != "authorization" ||
		wire.Terms != (keeperpin.Terms{Retention: "24h", Explicit: true, Key: "session-1", Tier: "priority"}) {
		t.Fatalf("plain OpenAI Responses request: %+v", wire)
	}
	for name, change := range map[string]func(*http.Request){
		"another host":        func(r *http.Request) { r.URL.Host = "relay.example" },
		"a port":              func(r *http.Request) { r.URL.Host = "api.openai.com:8443" },
		"http":                func(r *http.Request) { r.URL.Scheme = "http" },
		"a query":             func(r *http.Request) { r.URL.RawQuery = "x=1" },
		"compact":             func(r *http.Request) { r.URL.Path = "/v1/responses/compact" },
		"a Host override":     func(r *http.Request) { r.Host = "relay.example" },
		"another key":         func(r *http.Request) { r.Header.Set("Authorization", "Bearer sk-other") },
		"two bearers":         func(r *http.Request) { r.Header.Add("Authorization", "Bearer sk-fixture") },
		"no bearer":           func(r *http.Request) { r.Header.Del("Authorization") },
		"an organization":     func(r *http.Request) { r.Header.Set("OpenAI-Organization", "org-1") },
		"a project":           func(r *http.Request) { r.Header.Set("OpenAI-Project", "proj-1") },
		"a ChatGPT account":   func(r *http.Request) { r.Header.Set("Chatgpt-Account-Id", "acct") },
		"a cookie":            func(r *http.Request) { r.Header.Set("Cookie", "a=b") },
		"zstd":                func(r *http.Request) { r.Header.Set("Content-Encoding", "zstd") },
		"another media type":  func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
		"a GET":               func(r *http.Request) { r.Method = http.MethodGet },
		"a leaked keeper pin": func(r *http.Request) { r.Header.Set(keeperpin.Header, "x") },
	} {
		req := keeperOpenAIRequest(t, "https://api.openai.com/v1/responses", keeperOpenAIBody)
		change(req)
		if wire := info.prove(req); wire != nil {
			t.Errorf("%s: proved %+v", name, wire)
		}
	}
	if wire := (KeeperCodexRequest{Body: []byte(keeperOpenAIBody)}).prove(keeperOpenAIRequest(t, "https://api.openai.com/v1/responses", keeperOpenAIBody)); wire != nil {
		t.Errorf("a credential without a key proved %+v", wire)
	}
}

func TestKeeperCodexRequestTerms(t *testing.T) {
	for name, tc := range map[string]struct {
		body string
		ok   bool
	}{
		"no cache terms":            {`{"model":"gpt-5.5"}`, true},
		"a retention":               {`{"model":"gpt-5.5","prompt_cache_retention":"24h"}`, false},
		"a previous response":       {`{"model":"gpt-5.5","previous_response_id":"resp_1"}`, false},
		"another cache option":      {`{"model":"gpt-5.5","prompt_cache_options":{"ttl":"24h","scope":"org"}}`, false},
		"an empty ttl":              {`{"model":"gpt-5.5","prompt_cache_options":{"ttl":""}}`, false},
		"options that are a string": {`{"model":"gpt-5.5","prompt_cache_options":"24h"}`, false},
		"a numeric cache key":       {`{"model":"gpt-5.5","prompt_cache_key":1}`, false},
		"a numeric tier":            {`{"model":"gpt-5.5","service_tier":1}`, false},
	} {
		info := KeeperCodexRequest{Secret: "sk-fixture", Body: []byte(tc.body)}
		wire := info.prove(keeperOpenAIRequest(t, "https://api.openai.com/v1/responses", tc.body))
		if (wire != nil) != tc.ok {
			t.Errorf("%s: proved=%v, want %v", name, wire != nil, tc.ok)
		}
	}
	if wire := (KeeperCodexRequest{Secret: "sk-fixture", Body: []byte(`{"model":"gpt-5.5"}`)}).prove(
		keeperOpenAIRequest(t, "https://API.OPENAI.COM:443/v1/responses", `{"model":"gpt-5.5"}`)); wire == nil || wire.Terms != (keeperpin.Terms{}) {
		t.Fatalf("default port and no terms: %+v", wire)
	}
}
