package helps

import (
	"bytes"
	"net/http"
	"net/url"
	"strings"
	"testing"

	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func TestKeeperCompatRequestProvesMoonshot(t *testing.T) {
	const base = "https://api.moonshot.ai/v1"
	const body = `{"model":"kimi-k3","n":1}`
	info := KeeperCompatRequest{Auth: &coreauth.Auth{Provider: "openai-compatibility", Attributes: map[string]string{
		"base_url": base, "api_key": "fixture", "auth_kind": "apikey",
	}}, Body: []byte(body)}
	request := func() *http.Request {
		req, err := http.NewRequest(http.MethodPost, strings.TrimSuffix(info.Auth.Attributes["base_url"], "/")+"/chat/completions", bytes.NewReader(info.Body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer fixture")
		req.Header.Set("Content-Type", "application/json")
		return req
	}
	for _, endpoint := range []string{base, base + "/", "https://api.moonshot.ai:443/v1/"} {
		info.Auth.Attributes["base_url"] = endpoint
		if wire := info.prove(request()); wire == nil || wire.Host != "api.moonshot.ai" || wire.Signer != "authorization" || wire.Model != "kimi-k3" || wire.Terms.Explicit || wire.Terms.Retention != "" {
			t.Fatalf("wire %s: %+v", endpoint, wire)
		}
	}
	for _, endpoint := range []string{"http://api.moonshot.ai/v1", "https://API.MOONSHOT.AI/v1", "https://api.moonshot.ai:8443/v1", "https://api.moonshot.cn/v1", "https://api.kimi.com/v1", "https://openrouter.ai/api/v1", base + "/other", base + "?query", base + "#fragment"} {
		info.Auth.Attributes["base_url"] = endpoint
		if info.prove(request()) != nil {
			t.Errorf("accepted %s", endpoint)
		}
	}
	info.Auth.Attributes["base_url"] = base
	for name, edit := range map[string]func(*http.Request){
		"method":    func(r *http.Request) { r.Method = "GET" },
		"user":      func(r *http.Request) { r.URL.User = url.User("fixture") },
		"host":      func(r *http.Request) { r.Host = "relay.example" },
		"path":      func(r *http.Request) { r.URL.Path = "/v1/responses" },
		"query":     func(r *http.Request) { r.URL.RawQuery = "q=1" },
		"bearer":    func(r *http.Request) { r.Header.Set("Authorization", "Bearer other") },
		"duplicate": func(r *http.Request) { r.Header["authorization"] = []string{"Bearer fixture"} },
		"model":     func(r *http.Request) { r.GetBody = nil },
	} {
		req := request()
		edit(req)
		if info.prove(req) != nil {
			t.Errorf("accepted %s", name)
		}
	}
	for _, name := range []string{"Host", "X-Api-Key", "Api-Key", "Cookie", "Proxy-Authorization", "OpenAI-Organization", "OpenAI-Project", "Chatgpt-Account-Id", "X-Provimux-Keeper-Pin"} {
		req := request()
		req.Header.Set(name, "override")
		if info.prove(req) != nil {
			t.Errorf("accepted %s", name)
		}
	}
}
