package helps

import (
	"bytes"
	"net/http"
	"net/url"
	"strings"
	"testing"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
)

const (
	keeperGeminiModel = "gemini-3.8-flash"
	keeperGeminiBody  = `{"model":"` + keeperGeminiModel + `","contents":[{"role":"user","parts":[{"text":"hi"}]}],"generationConfig":{"maxOutputTokens":16}}`
	keeperGeminiKey   = "AIza-fixture"
)

func keeperGeminiURL(stream bool) string {
	if stream {
		return "https://generativelanguage.googleapis.com/v1beta/models/" + keeperGeminiModel + ":streamGenerateContent?alt=sse"
	}
	return "https://generativelanguage.googleapis.com/v1beta/models/" + keeperGeminiModel + ":generateContent"
}

func keeperGeminiRequest(t *testing.T, target, body string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(http.MethodPost, target, bytes.NewReader([]byte(body)))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Goog-Api-Key", keeperGeminiKey)
	req.Header.Set("Content-Type", "application/json")
	return req
}

func TestKeeperGeminiGenerationConfig(t *testing.T) {
	for _, cfg := range []string{"generationConfig", "generation_config"} {
		for _, field := range []string{"candidateCount", "candidate_count", "responseModalities", "response_modalities"} {
			values := map[string]bool{"1": true, "0": false, "-1": false, "1.5": false, "2": false, "null": false, `"1"`: false}
			if strings.HasPrefix(field, "response") {
				values = map[string]bool{`["TEXT"]`: true, `["TEXT","IMAGE"]`: false, `["AUDIO"]`: false, `"TEXT"`: false, "null": false}
			}
			for value, want := range values {
				body := `{"` + cfg + `":{"` + field + `":` + value + `}}`
				if got := keeperGeminiTextOnly(ojson.Parse(body)); got != want {
					t.Errorf("%s: allowed=%v, want %v", body, got, want)
				}
			}
		}
	}
	for _, body := range []string{
		`{"generationConfig":{"candidateCount":1,"candidate_count":1}}`,
		`{"generation_config":{"responseModalities":["TEXT"],"response_modalities":["IMAGE"]}}`,
		`{"generationConfig":{"candidateCount":1},"generation_config":{"candidate_count":2}}`,
	} {
		if keeperGeminiTextOnly(ojson.Parse(body)) {
			t.Errorf("ambiguous request accepted: %s", body)
		}
	}
}

func TestKeeperGeminiRequestProve(t *testing.T) {
	for _, stream := range []bool{false, true} {
		info := KeeperGeminiRequest{Secret: keeperGeminiKey, Stream: stream, Body: []byte(keeperGeminiBody)}
		wire := info.prove(keeperGeminiRequest(t, keeperGeminiURL(stream), keeperGeminiBody))
		if wire == nil || wire.Model != keeperGeminiModel || wire.Host != "generativelanguage.googleapis.com" || wire.Signer != "" ||
			wire.Workspace != "" || wire.Terms != (keeperpin.Terms{}) {
			t.Fatalf("stream=%v: plain generateContent request: %+v", stream, wire)
		}
		// The other send's path and query never prove.
		if wire := info.prove(keeperGeminiRequest(t, keeperGeminiURL(!stream), keeperGeminiBody)); wire != nil {
			t.Errorf("stream=%v: the other method proved %+v", stream, wire)
		}
		for name, change := range map[string]func(*http.Request){
			"another host":        func(r *http.Request) { r.URL.Host = "relay.example" },
			"a port":              func(r *http.Request) { r.URL.Host = "generativelanguage.googleapis.com:8443" },
			"http":                func(r *http.Request) { r.URL.Scheme = "http" },
			"a user":              func(r *http.Request) { r.URL.User = url.User("u") },
			"an alt form":         func(r *http.Request) { r.URL.RawQuery = "$alt=json;enum-encoding=int" },
			"a key in the query":  func(r *http.Request) { r.URL.RawQuery = strings.TrimPrefix(r.URL.RawQuery+"&key=x", "&") },
			"token counting":      func(r *http.Request) { r.URL.Path = "/v1beta/models/" + keeperGeminiModel + ":countTokens" },
			"another API version": func(r *http.Request) { r.URL.Path = strings.Replace(r.URL.Path, "/v1beta/", "/v1/", 1) },
			"a tuned model":       func(r *http.Request) { r.URL.Path = strings.Replace(r.URL.Path, "/models/", "/tunedModels/", 1) },
			"another model": func(r *http.Request) {
				r.URL.Path = strings.Replace(r.URL.Path, keeperGeminiModel, "gemini-3.6-flash", 1)
			},
			"a Host override":         func(r *http.Request) { r.Host = "relay.example" },
			"another key":             func(r *http.Request) { r.Header.Set("X-Goog-Api-Key", "AIza-other") },
			"two keys":                func(r *http.Request) { r.Header.Add("X-Goog-Api-Key", keeperGeminiKey) },
			"no key":                  func(r *http.Request) { r.Header.Del("X-Goog-Api-Key") },
			"a bearer":                func(r *http.Request) { r.Header.Set("Authorization", "Bearer ya29.fixture") },
			"an x-api-key":            func(r *http.Request) { r.Header.Set("X-Api-Key", keeperGeminiKey) },
			"an api-key":              func(r *http.Request) { r.Header.Set("Api-Key", keeperGeminiKey) },
			"a billing project":       func(r *http.Request) { r.Header.Set("X-Goog-User-Project", "project-1") },
			"a cookie":                func(r *http.Request) { r.Header.Set("Cookie", "a=b") },
			"a proxy authorization":   func(r *http.Request) { r.Header.Set("Proxy-Authorization", "Basic eA==") },
			"a leaked keeper pin":     func(r *http.Request) { r.Header.Set(keeperpin.Header, "x") },
			"gzip":                    func(r *http.Request) { r.Header.Set("Content-Encoding", "gzip") },
			"another media type":      func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") },
			"a GET":                   func(r *http.Request) { r.Method = http.MethodGet },
			"a body it cannot reread": func(r *http.Request) { r.GetBody = nil },
		} {
			req := keeperGeminiRequest(t, keeperGeminiURL(stream), keeperGeminiBody)
			change(req)
			if wire := info.prove(req); wire != nil {
				t.Errorf("stream=%v %s: proved %+v", stream, name, wire)
			}
		}
		for name, body := range map[string]string{
			"another body model":      strings.Replace(keeperGeminiBody, `"model":"`+keeperGeminiModel+`"`, `"model":"gemini-3.6-flash"`, 1),
			"a body model not a name": strings.Replace(keeperGeminiBody, `"model":"`+keeperGeminiModel+`"`, `"model":7`, 1),
			"an explicit cache":       strings.Replace(keeperGeminiBody, `"contents"`, `"cachedContent":"cachedContents/c1","contents"`, 1),
			"an explicit snake cache": strings.Replace(keeperGeminiBody, `"contents"`, `"cached_content":"cachedContents/c1","contents"`, 1),
			"two candidates":          strings.Replace(keeperGeminiBody, `"maxOutputTokens":16`, `"maxOutputTokens":16,"candidateCount":2`, 1),
			"two snake candidates":    strings.Replace(keeperGeminiBody, `}}`, `},"generation_config":{"candidate_count":2}}`, 1),
			"a candidate count text":  strings.Replace(keeperGeminiBody, `"maxOutputTokens":16`, `"maxOutputTokens":16,"candidateCount":"1"`, 1),
			"a duplicate member":      strings.Replace(keeperGeminiBody, `"maxOutputTokens":16`, `"maxOutputTokens":16,"maxOutputTokens":4096`, 1),
			"no object":               `[` + keeperGeminiBody + `]`,
		} {
			proof := KeeperGeminiRequest{Secret: keeperGeminiKey, Stream: stream, Body: []byte(body)}
			if wire := proof.prove(keeperGeminiRequest(t, keeperGeminiURL(stream), body)); wire != nil {
				t.Errorf("stream=%v %s: proved %+v", stream, name, wire)
			}
		}
		one := strings.Replace(keeperGeminiBody, `"maxOutputTokens":16`, `"maxOutputTokens":16,"candidateCount":1`, 1)
		if wire := (KeeperGeminiRequest{Secret: keeperGeminiKey, Stream: stream, Body: []byte(one)}).prove(keeperGeminiRequest(t, keeperGeminiURL(stream), one)); wire == nil {
			t.Errorf("stream=%v: one candidate asked for did not prove", stream)
		}
		if wire := (KeeperGeminiRequest{Stream: stream, Body: []byte(keeperGeminiBody)}).prove(keeperGeminiRequest(t, keeperGeminiURL(stream), keeperGeminiBody)); wire != nil {
			t.Errorf("stream=%v: a credential without a key proved %+v", stream, wire)
		}
	}
}
