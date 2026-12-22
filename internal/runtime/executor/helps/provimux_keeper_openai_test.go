package helps

import (
	"bytes"
	"net/http"
	"testing"

	"github.com/MoeForge/moego/ojson"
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
	info := KeeperCodexRequest{Secret: "sk-fixture", Doc: ojson.NewDoc([]byte(keeperOpenAIBody))}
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
	if wire := (KeeperCodexRequest{Doc: ojson.NewDoc([]byte(keeperOpenAIBody))}).prove(keeperOpenAIRequest(t, "https://api.openai.com/v1/responses", keeperOpenAIBody)); wire != nil {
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
		info := KeeperCodexRequest{Secret: "sk-fixture", Doc: ojson.NewDoc([]byte(tc.body))}
		wire := info.prove(keeperOpenAIRequest(t, "https://api.openai.com/v1/responses", tc.body))
		if (wire != nil) != tc.ok {
			t.Errorf("%s: proved=%v, want %v", name, wire != nil, tc.ok)
		}
	}
	if wire := (KeeperCodexRequest{Secret: "sk-fixture", Doc: ojson.NewDoc([]byte(`{"model":"gpt-5.5"}`))}).prove(
		keeperOpenAIRequest(t, "https://API.OPENAI.COM:443/v1/responses", `{"model":"gpt-5.5"}`)); wire == nil || wire.Terms != (keeperpin.Terms{}) {
		t.Fatalf("default port and no terms: %+v", wire)
	}
}

// A login's Responses POST goes to the ChatGPT Codex backend and names its own
// workspace exactly once; the login strips prompt_cache_options, so its wire
// carries no ttl.
const keeperLoginBody = `{"model":"gpt-5.5","input":"hi","prompt_cache_key":"session-1"}`

func keeperLoginRequest(t *testing.T, target string) *http.Request {
	t.Helper()
	req := keeperOpenAIRequest(t, target, keeperLoginBody)
	req.Header.Set("Authorization", "Bearer token-login")
	req.Header.Set("Chatgpt-Account-Id", "workspace-1")
	return req
}

func TestKeeperCodexRequestProveLogin(t *testing.T) {
	const backend = "https://chatgpt.com/backend-api/codex/responses"
	info := KeeperCodexRequest{Secret: "token-login", Login: true, AccountID: "workspace-1", Doc: ojson.NewDoc([]byte(keeperLoginBody))}
	wire := info.prove(keeperLoginRequest(t, backend))
	if wire == nil || wire.Model != "gpt-5.5" || wire.Host != "chatgpt.com" || wire.Signer != "authorization" ||
		wire.Workspace != "workspace-1" || wire.Terms != (keeperpin.Terms{Key: "session-1"}) {
		t.Fatalf("plain login Responses request: %+v", wire)
	}
	if wire = info.prove(keeperLoginRequest(t, "https://CHATGPT.COM:443/backend-api/codex/responses")); wire == nil || wire.Host != "chatgpt.com" {
		t.Fatalf("default port: %+v", wire)
	}
	for name, change := range map[string]func(*http.Request){
		"OpenAI's API":         func(r *http.Request) { r.URL.Host, r.URL.Path = "api.openai.com", "/v1/responses" },
		"another host":         func(r *http.Request) { r.URL.Host = "relay.example" },
		"a port":               func(r *http.Request) { r.URL.Host = "chatgpt.com:8443" },
		"http":                 func(r *http.Request) { r.URL.Scheme = "http" },
		"a query":              func(r *http.Request) { r.URL.RawQuery = "x=1" },
		"compact":              func(r *http.Request) { r.URL.Path = "/backend-api/codex/responses/compact" },
		"a Host override":      func(r *http.Request) { r.Host = "relay.example" },
		"a Host header":        func(r *http.Request) { r.Header.Set("Host", "relay.example") },
		"another token":        func(r *http.Request) { r.Header.Set("Authorization", "Bearer token-other") },
		"two bearers":          func(r *http.Request) { r.Header.Add("Authorization", "Bearer token-login") },
		"no bearer":            func(r *http.Request) { r.Header.Del("Authorization") },
		"no workspace":         func(r *http.Request) { r.Header.Del("Chatgpt-Account-Id") },
		"another workspace":    func(r *http.Request) { r.Header.Set("Chatgpt-Account-Id", "workspace-2") },
		"two workspaces":       func(r *http.Request) { r.Header.Add("Chatgpt-Account-Id", "workspace-1") },
		"a workspace in parts": func(r *http.Request) { r.Header["chatgpt-account-id"] = []string{"workspace-1"} },
		"an organization":      func(r *http.Request) { r.Header.Set("OpenAI-Organization", "org-1") },
		"a project":            func(r *http.Request) { r.Header.Set("OpenAI-Project", "proj-1") },
		"an API key header":    func(r *http.Request) { r.Header.Set("X-Api-Key", "sk-1") },
		"an Api-Key header":    func(r *http.Request) { r.Header.Set("Api-Key", "sk-1") },
		"a proxy credential":   func(r *http.Request) { r.Header.Set("Proxy-Authorization", "Basic x") },
		"a cookie":             func(r *http.Request) { r.Header.Set("Cookie", "a=b") },
		"zstd":                 func(r *http.Request) { r.Header.Set("Content-Encoding", "zstd") },
		"another media type":   func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
		"a GET":                func(r *http.Request) { r.Method = http.MethodGet },
		"a leaked keeper pin":  func(r *http.Request) { r.Header.Set(keeperpin.Header, "x") },
	} {
		req := keeperLoginRequest(t, backend)
		change(req)
		if wire := info.prove(req); wire != nil {
			t.Errorf("%s: proved %+v", name, wire)
		}
	}
	for name, body := range map[string]string{
		"a retention":         `{"model":"gpt-5.5","prompt_cache_retention":"24h"}`,
		"a previous response": `{"model":"gpt-5.5","previous_response_id":"resp_1"}`,
	} {
		login := info
		login.Doc = ojson.NewDoc([]byte(body))
		if wire := login.prove(keeperLoginRequest(t, backend)); wire != nil {
			t.Errorf("%s: proved %+v", name, wire)
		}
	}
	for name, other := range map[string]KeeperCodexRequest{
		"a login without a workspace": {Secret: "token-login", Login: true, Doc: ojson.NewDoc([]byte(keeperLoginBody))},
		"a login without a token":     {Login: true, AccountID: "workspace-1", Doc: ojson.NewDoc([]byte(keeperLoginBody))},
		"an API key":                  {Secret: "token-login", Doc: ojson.NewDoc([]byte(keeperLoginBody))},
	} {
		if wire := other.prove(keeperLoginRequest(t, backend)); wire != nil {
			t.Errorf("%s: proved %+v", name, wire)
		}
	}
	// An API key's own request still proves, and names OpenAI's host.
	if wire := (KeeperCodexRequest{Secret: "sk-fixture", Doc: ojson.NewDoc([]byte(keeperOpenAIBody))}).prove(
		keeperOpenAIRequest(t, "https://api.openai.com/v1/responses", keeperOpenAIBody)); wire == nil || wire.Host != "api.openai.com" || wire.Workspace != "" {
		t.Fatalf("API key wire host: %+v", wire)
	}
}
