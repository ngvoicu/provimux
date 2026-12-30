package helps

import (
	"bytes"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestKeeperCompatRequestProvesOpenRouter(t *testing.T) {
	const model = "anthropic/claude-haiku-5.5"
	const body = `{"model":"` + model + `","prompt_cache_key":"key","messages":[{"role":"user","content":[{"type":"text","text":"hi","cache_control":{"type":"ephemeral"}}]}]}`
	info := KeeperCompatRequest{Auth: &coreauth.Auth{Provider: "openai-compatibility", Attributes: map[string]string{
		"base_url": testOpenRouterBaseURL, "api_key": "fixture", "auth_kind": "apikey",
	}}}
	request := func(body string) *http.Request {
		info.Body = []byte(body)
		req, err := http.NewRequest(http.MethodPost, strings.TrimSuffix(info.Auth.Attributes["base_url"], "/")+"/chat/completions", bytes.NewReader(info.Body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer fixture")
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("X-Session-Id", "session")
		return req
	}
	for _, endpoint := range []string{testOpenRouterBaseURL, testOpenRouterBaseURL + "/", "https://openrouter.ai:443/api/v1"} {
		info.Auth.Attributes["base_url"] = endpoint
		wire := info.prove(request(body))
		if wire == nil || wire.Host != "openrouter.ai" || wire.Signer != "authorization" || wire.Model != model ||
			wire.Terms != (keeperpin.Terms{Key: "key", SessionID: "session"}) {
			t.Fatalf("wire %s: %+v", endpoint, wire)
		}
	}
	for _, endpoint := range []string{"http://openrouter.ai/api/v1", "https://eu.openrouter.ai/api/v1", "https://openrouter.ai:8443/api/v1", "https://openrouter.ai/v1",
		"https://relay.example/api/v1", testOpenRouterBaseURL + "/other", testOpenRouterBaseURL + "?query", "https://api.moonshot.ai/v1"} {
		info.Auth.Attributes["base_url"] = endpoint
		if info.prove(request(body)) != nil {
			t.Errorf("accepted %s", endpoint)
		}
	}
	info.Auth.Attributes["base_url"] = testOpenRouterBaseURL
	for name, edit := range map[string]func(*http.Request){
		"method":            func(r *http.Request) { r.Method = "GET" },
		"user":              func(r *http.Request) { r.URL.User = url.User("fixture") },
		"host":              func(r *http.Request) { r.Host = "relay.example" },
		"path":              func(r *http.Request) { r.URL.Path = "/api/v1/responses" },
		"query":             func(r *http.Request) { r.URL.RawQuery = "q=1" },
		"bearer":            func(r *http.Request) { r.Header.Set("Authorization", "Bearer other") },
		"model unread":      func(r *http.Request) { r.GetBody = nil },
		"compressed":        func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") },
		"no session":        func(r *http.Request) { r.Header.Del("X-Session-Id") },
		"empty session":     func(r *http.Request) { r.Header.Set("X-Session-Id", "") },
		"duplicate session": func(r *http.Request) { r.Header["x-session-id"] = []string{"session"} },
	} {
		req := request(body)
		edit(req)
		if info.prove(req) != nil {
			t.Errorf("accepted %s", name)
		}
	}
	for _, name := range []string{"Host", "X-Api-Key", "Api-Key", "Cookie", "Proxy-Authorization", "OpenAI-Organization", "OpenAI-Project", "Chatgpt-Account-Id", "X-Provimux-Keeper-Pin"} {
		req := request(body)
		req.Header.Set(name, "override")
		if info.prove(req) != nil {
			t.Errorf("accepted %s", name)
		}
	}
	for _, changed := range []string{
		strings.Replace(body, `"key"`, `1`, 1),
		strings.Replace(body, `{"model"`, `{"provider":{"order":["anthropic"]},"model"`, 1),
		strings.Replace(body, `{"model"`, `{"prompt_cache_options":{"ttl":"12h","mode":"explicit"},"model"`, 1),
	} {
		if info.prove(request(changed)) != nil {
			t.Errorf("accepted %s", changed)
		}
	}
}
