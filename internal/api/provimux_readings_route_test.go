package api

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	configaccess "github.com/router-for-me/CLIProxyAPI/v8/internal/access/config_access"
	proxyconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/home"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/redisqueue"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Provimux: the read-only v2 readings mirror through the real router and middleware (prices-and-cache.md 6.4).
// The publication is invented and served by a transport in this process that counts every request it gets: a
// mirror request never makes one. Keys are synthetic.

const (
	mirrorKey   = "sk-mirror-test"
	mirrorMeta  = "/v1/provimux/readings/v2/meta"
	mirrorShard = "/v1/provimux/readings/v2/readings/openai"
	mirrorYAML  = "config-version: 8\nmodels:\n  published-lists: true\naccess:\n  api-keys:\n    - " + mirrorKey + "\n"
)

// date-safe: the readings client runs on this fixed clock, and every snapshot is dated from it
var mirrorClock = time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC)

func mirrorGeneratedAt(rev int) string {
	return mirrorClock.Add(time.Duration(rev) * time.Second).Format(time.RFC3339)
}

// mirrorPublication is revision rev of an invented v2 publication: /meta and openai's readings, keyed by the path
// the client asks for. Odd spacing and fields the gateway does not read leave a verbatim copy the only match.
func mirrorPublication(rev int) map[string][]byte {
	snapshot := fmt.Sprintf(`"contract_version": 2, "dataset_version": "rev-%d", "generated_at": %q`, rev, mirrorGeneratedAt(rev))
	return map[string][]byte{
		"/api/v2/meta":            fmt.Appendf(nil, "{ %s,\n  \"directory\": {\"providers\": [\"openai\"], \"pi_routes\": []}, \"unread\": [1, 2] }\n", snapshot),
		"/api/v2/readings/openai": fmt.Appendf(nil, "{\"meta\": { %s },\n \"data\": {\"provider\": \"openai\", \"listing\": null, \"readings\": [], \"unread\": {}}}", snapshot),
	}
}

type mirrorTransport func(*http.Request) (*http.Response, error)

func (f mirrorTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

type mirrorFixture struct {
	t        *testing.T
	server   *Server
	client   *readings.Client
	revision int    // the publication the transport serves; changed between refreshes only
	etag     string // the ETag header sent with every body; "" sends none
	failing  bool   // the transport answers 503
	requests atomic.Int64
}

// newMirrorFixture is a server of the config yaml whose held readings come from a client of the fixture's
// transport, cold until refresh is called. The client asks for openai and anthropic; the publication lists openai
// only.
func newMirrorFixture(t *testing.T, yaml string, opts ...ServerOption) *mirrorFixture {
	t.Helper()
	return newMirrorFixtureWithConfig(t, parseTestServerConfigYAML(t, yaml), opts...)
}

func newMirrorFixtureWithConfig(t *testing.T, cfg *proxyconfig.Config, opts ...ServerOption) *mirrorFixture {
	t.Helper()
	f := &mirrorFixture{t: t, revision: 1, etag: `"rev-1"`}
	client, err := readings.NewClient(readings.Options{
		Transport: mirrorTransport(f.serve), Providers: []string{"openai", "anthropic"},
		Now: func() time.Time { return mirrorClock.Add(time.Hour) },
	})
	if err != nil {
		t.Fatal(err)
	}
	f.client = client
	f.server = newTestServerWithConfig(t, cfg, opts...)
	f.server.handlers.AuthManager.SetProvimuxUsageHooks(&auth.ProvimuxUsageHooks{Catalog: client.Held})
	return f
}

func (f *mirrorFixture) serve(req *http.Request) (*http.Response, error) {
	f.requests.Add(1)
	status, body := http.StatusOK, mirrorPublication(f.revision)[req.URL.Path]
	if f.failing {
		status, body = http.StatusServiceUnavailable, nil
	}
	header := http.Header{}
	if f.etag != "" {
		header.Set("ETag", f.etag)
	}
	return &http.Response{Request: req, StatusCode: status, Header: header, Body: io.NopCloser(bytes.NewReader(body))}, nil
}

func (f *mirrorFixture) refresh() {
	f.t.Helper()
	if err := f.client.Refresh(context.Background()); err != nil {
		f.t.Fatal(err)
	}
}

// do sends one request with the client key (none for "") and header pairs.
func (f *mirrorFixture) do(method, path, key string, header ...string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, path, nil)
	if key != "" {
		req.Header.Set("Authorization", "Bearer "+key)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Add(header[i], header[i+1])
	}
	rec := httptest.NewRecorder()
	f.server.engine.ServeHTTP(rec, req)
	return rec
}

func (f *mirrorFixture) get(path, key string, header ...string) *httptest.ResponseRecorder {
	return f.do(http.MethodGet, path, key, header...)
}

// wantHeld checks an answer of a held asset of revision rev: the status, the body (none on 304) and every
// representation header, the stored ETag verbatim ("" for none).
func wantHeld(t *testing.T, rec *httptest.ResponseRecorder, status int, body []byte, etag string, rev int) {
	t.Helper()
	wantCT := "application/json; charset=utf-8"
	if status == http.StatusNotModified {
		body = nil
		wantCT = ""
	}
	h := rec.Header()
	_, hasETag := h["Etag"]
	_, hasCT := h["Content-Type"]
	if rec.Code != status || !bytes.Equal(rec.Body.Bytes(), body) ||
		h.Get("Content-Type") != wantCT || (status == http.StatusNotModified && hasCT) ||
		h.Get("Cache-Control") != "private, no-cache" ||
		h.Get("X-Content-Type-Options") != "nosniff" || h.Get("X-Dataset-Version") != fmt.Sprintf("rev-%d", rev) ||
		h.Get("X-Dataset-Generated-At") != mirrorGeneratedAt(rev) || h.Get("ETag") != etag || hasETag != (etag != "") ||
		h.Get("Retry-After") != "" {
		t.Fatalf("got %d %v %q, want %d, ETag %q, revision %d, %q", rec.Code, h, rec.Body.String(), status, etag, rev, body)
	}
}

// wantRefusal checks a refusal: status, code, a message, and that it is never stored.
func wantRefusal(t *testing.T, rec *httptest.ResponseRecorder, status int, code string) {
	t.Helper()
	var answer struct {
		Error struct{ Code, Message string }
	}
	if rec.Code != status || json.Unmarshal(rec.Body.Bytes(), &answer) != nil || answer.Error.Code != code ||
		answer.Error.Message == "" || rec.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("got %d %q (Cache-Control %q), want %d %s", rec.Code, rec.Body.String(), rec.Header().Get("Cache-Control"), status, code)
	}
	wantRetry := ""
	if code == "readings_unavailable" {
		wantRetry = "30"
	}
	if retry := rec.Header().Get("Retry-After"); retry != wantRetry {
		t.Fatalf("%s: Retry-After %q, want %q", code, retry, wantRetry)
	}
}

// The held snapshot, byte for byte, with nothing fetched on a request, also after a refresh fails.
func TestProvimuxReadingsMirrorServesHeldBytes(t *testing.T) {
	f := newMirrorFixture(t, mirrorYAML)
	f.refresh()
	held := f.requests.Load()
	publication := mirrorPublication(1)
	assets := map[string][]byte{mirrorMeta: publication["/api/v2/meta"], mirrorShard: publication["/api/v2/readings/openai"]}
	for path, body := range assets {
		wantHeld(t, f.get(path, mirrorKey), http.StatusOK, body, `"rev-1"`, 1)
	}
	for _, id := range []string{"OpenAI", "_openai", "op%C3%A9nai", "open%20ai"} {
		wantRefusal(t, f.get("/v1/provimux/readings/v2/readings/"+id, mirrorKey), http.StatusNotFound, "not_found")
	}
	// anthropic is in the gateway's set and not in the publication; the other is outside the set.
	for _, id := range []string{"anthropic", "not-in-the-set"} {
		wantRefusal(t, f.get("/v1/provimux/readings/v2/readings/"+id, mirrorKey), http.StatusNotFound, "reading_not_cached")
	}
	if got := f.requests.Load(); got != held {
		t.Fatalf("mirror requests reached the transport %d times", got-held)
	}

	f.failing = true
	if err := f.client.Refresh(context.Background()); err == nil {
		t.Fatal("failed refresh reported success")
	}
	for path, body := range assets {
		wantHeld(t, f.get(path, mirrorKey), http.StatusOK, body, `"rev-1"`, 1)
	}
}

// If-None-Match against a strong, a weak and no stored validator: 304 only when it names the held one.
func TestProvimuxReadingsMirrorConditional(t *testing.T) {
	cases := []struct {
		header []string
		match  bool // against a stored "rev-1" or W/"rev-1"; never against none
	}{
		{[]string{`*`}, true},
		{[]string{`"rev-1"`}, true},
		{[]string{`W/"rev-1"`}, true},
		{[]string{`"stale", W/"rev-1"`}, true},
		{[]string{` "stale" ,"rev-1" `}, true},
		{[]string{`"stale"`, `"rev-1"`}, true},
		{[]string{`"stale"`}, false},
		{[]string{`rev-1`}, false},
		{[]string{`"rev-1`}, false},
		{[]string{`"z,*,q"`}, false},
		{[]string{`W/rev-1`}, false},
		{[]string{`"REV-1"`}, false},
		{[]string{``}, false},
	}
	for _, stored := range []string{`"rev-1"`, `W/"rev-1"`, ""} {
		t.Run("stored "+stored, func(t *testing.T) {
			f := newMirrorFixture(t, mirrorYAML)
			f.etag = stored
			f.refresh()
			publication := mirrorPublication(1)
			for path, body := range map[string][]byte{mirrorMeta: publication["/api/v2/meta"], mirrorShard: publication["/api/v2/readings/openai"]} {
				for _, tc := range cases {
					var header []string
					for _, value := range tc.header {
						header = append(header, "If-None-Match", value)
					}
					status := http.StatusOK
					if tc.match && stored != "" {
						status = http.StatusNotModified
					}
					wantHeld(t, f.get(path, mirrorKey, header...), status, body, stored, 1)
				}
			}
		})
	}
	t.Run("quoted commas and unclosed quotes", func(t *testing.T) {
		f := newMirrorFixture(t, mirrorYAML)
		f.etag = `"a,b"`
		f.refresh()
		publication := mirrorPublication(1)
		body := publication["/api/v2/meta"]
		for _, tc := range []struct {
			inm  string
			want int
		}{
			{`W/"a,b"`, http.StatusNotModified},
			{`"a,b"`, http.StatusNotModified},
			{`"stale", W/"a,b"`, http.StatusNotModified},
			{`"a"`, http.StatusOK},
			{`"a,b`, http.StatusOK},
			{`"z,*,q"`, http.StatusOK},
			{`"z, *`, http.StatusOK},
		} {
			wantHeld(t, f.get(mirrorMeta, mirrorKey, "If-None-Match", tc.inm), tc.want, body, `"a,b"`, 1)
		}
	})
}

func TestProvimuxReadingsMirrorRefusals(t *testing.T) {
	paths := []string{mirrorMeta, mirrorShard}
	t.Run("a query string, before anything else", func(t *testing.T) {
		for _, yaml := range []string{mirrorYAML, strings.Replace(mirrorYAML, "published-lists: true", "published-lists: false", 1)} {
			f := newMirrorFixture(t, yaml)
			for _, path := range paths {
				for _, query := range []string{"?include=figures", "?x", "?="} {
					wantRefusal(t, f.get(path+query, mirrorKey), http.StatusBadRequest, "invalid_parameters")
				}
			}
		}
	})
	t.Run("published lists off", func(t *testing.T) {
		for _, yaml := range []string{
			strings.Replace(mirrorYAML, "published-lists: true", "published-lists: false", 1),
			strings.Replace(mirrorYAML, "models:\n  published-lists: true\n", "", 1), // unset: off in a test binary
		} {
			f := newMirrorFixture(t, yaml)
			f.refresh()
			for _, path := range paths {
				wantRefusal(t, f.get(path, mirrorKey), http.StatusServiceUnavailable, "readings_disabled")
			}
		}
	})
	t.Run("nothing held", func(t *testing.T) {
		f := newMirrorFixture(t, mirrorYAML)
		for _, path := range paths {
			wantRefusal(t, f.get(path, mirrorKey), http.StatusServiceUnavailable, "readings_unavailable")
		}
		built, err := readings.BuildCatalog(readings.Snapshot{ContractVersion: 2, DatasetVersion: "built", GeneratedAt: readings.Instant(mirrorGeneratedAt(0))})
		if err != nil {
			t.Fatal(err)
		}
		for _, catalog := range []func() *readings.Catalog{func() *readings.Catalog { return built }, nil} {
			f.server.handlers.AuthManager.SetProvimuxUsageHooks(&auth.ProvimuxUsageHooks{Catalog: catalog})
			for _, path := range paths {
				wantRefusal(t, f.get(path, mirrorKey), http.StatusServiceUnavailable, "readings_unavailable")
			}
		}
		if f.requests.Load() != 0 {
			t.Fatal("a cold mirror fetched")
		}
	})
}

// Home mode with no heartbeat: the mirror answers locally, a client key first, never Home's bare 503; the
// session-route paths keep it.
func TestProvimuxReadingsMirrorHomeMode(t *testing.T) {
	previous, queue := home.Current(), redisqueue.Enabled()
	home.ClearCurrent()
	t.Cleanup(func() { home.SetCurrent(previous); redisqueue.SetEnabled(queue) })
	for _, keyed := range []bool{true, false} {
		yaml := mirrorYAML
		if !keyed {
			yaml = strings.Replace(mirrorYAML, "    - "+mirrorKey+"\n", "", 1)
		}
		cfg := parseTestServerConfigYAML(t, yaml)
		cfg.Home.Enabled = true
		f := newMirrorFixtureWithConfig(t, cfg)
		f.refresh()
		for _, path := range []string{mirrorMeta, "/v1/provimux/readings/v2/%6deta", mirrorShard} {
			if keyed {
				if rec := f.get(path, ""); rec.Code != http.StatusUnauthorized || rec.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("Home, no key %s: %d %q Cache-Control=%q", path, rec.Code, rec.Body.String(), rec.Header().Get("Cache-Control"))
				}
				wantRefusal(t, f.get(path, mirrorKey), http.StatusServiceUnavailable, "readings_disabled")
				continue
			}
			wantRefusal(t, f.get(path, ""), http.StatusServiceUnavailable, "readings_disabled")
		}
		if rec := f.get(mirrorShard+"/extra", mirrorKey); rec.Code != http.StatusServiceUnavailable || rec.Body.Len() != 0 {
			t.Fatalf("Home, extra path: %d %q, want the bare 503", rec.Code, rec.Body.String())
		}
		for _, path := range []string{"/v1/provimux/session-route", "/v1/provimux/session-route/release"} {
			if rec := f.do(http.MethodPost, path, mirrorKey); rec.Code != http.StatusServiceUnavailable || rec.Body.Len() != 0 {
				t.Fatalf("Home, %s: %d %q, want the bare 503", path, rec.Code, rec.Body.String())
			}
		}
	}
}

// The /v1 group's own rules: a client key (401), then the protocol (406), loopback without keys, safe mode (403).
func TestProvimuxReadingsMirrorAccess(t *testing.T) {
	paths := []string{mirrorMeta, mirrorShard}
	t.Run("client key and protocol", func(t *testing.T) {
		f := newMirrorFixture(t, mirrorYAML)
		f.refresh()
		for _, path := range paths {
			for _, tc := range []struct {
				key, protocol string
				want          int
			}{
				{"", "", http.StatusUnauthorized},
				{"sk-unknown", "", http.StatusUnauthorized},
				{"", "2", http.StatusUnauthorized},
				{mirrorKey, "2", http.StatusNotAcceptable},
				{mirrorKey, "3", http.StatusOK},
				{mirrorKey, "", http.StatusOK},
			} {
				var header []string
				if tc.protocol != "" {
					header = []string{handlers.ProvimuxProtocolHeader, tc.protocol}
				}
				rec := f.get(path, tc.key, header...)
				if rec.Code != tc.want {
					t.Fatalf("%s key %q protocol %q: %d %q, want %d", path, tc.key, tc.protocol, rec.Code, rec.Body.String(), tc.want)
				}
				if tc.want != http.StatusOK && rec.Header().Get("Cache-Control") != "no-store" {
					t.Fatalf("%s key %q protocol %q (%d): Cache-Control = %q, want no-store", path, tc.key, tc.protocol, rec.Code, rec.Header().Get("Cache-Control"))
				}
			}
		}
	})
	t.Run("loopback without client keys", func(t *testing.T) {
		restore := configaccess.SetEmptyListOpenForTests(false)
		t.Cleanup(func() { configaccess.SetEmptyListOpenForTests(restore); configaccess.ResetDecisionForTests() })
		configaccess.ResetDecisionForTests()
		cfg := parseTestServerConfigYAML(t, "config-version: 8\nserver:\n  host: \"127.0.0.1\"\nmodels:\n  published-lists: true\n"+
			"access:\n  allow-unauthenticated: true\n  api-keys: []\n")
		f := newMirrorFixtureWithConfig(t, cfg)
		f.refresh()
		if rec := f.get(mirrorMeta, ""); rec.Code != http.StatusUnauthorized {
			t.Fatalf("before the start decided: %d", rec.Code)
		}
		if err := f.server.provimuxDecideListenerAccess(cfg, tcpAddr("127.0.0.1")); err != nil {
			t.Fatal(err)
		}
		for _, path := range paths {
			if rec := f.get(path, ""); rec.Code != http.StatusOK {
				t.Fatalf("%s on loopback without a key: %d %q", path, rec.Code, rec.Body.String())
			}
		}
	})
	t.Run("template keys", func(t *testing.T) {
		f := newMirrorFixture(t, strings.Replace(mirrorYAML, mirrorKey, "your-api-key-1", 1), WithExampleAPIKeySafeMode())
		f.refresh()
		for _, path := range paths {
			rec := f.get(path, "your-api-key-1")
			if rec.Code != http.StatusForbidden {
				t.Fatalf("%s in safe mode: %d %q", path, rec.Code, rec.Body.String())
			}
			if rec.Header().Get("Cache-Control") != "no-store" {
				t.Fatalf("%s in safe mode: Cache-Control = %q, want no-store", path, rec.Header().Get("Cache-Control"))
			}
		}
	})
}

func TestProvimuxReadingsMirrorHTTP1Wire(t *testing.T) {
	f := newMirrorFixture(t, mirrorYAML)
	f.refresh()
	srv := httptest.NewServer(f.server.Handler())
	defer srv.Close()

	client := srv.Client()
	pub := mirrorPublication(1)
	assets := map[string][]byte{
		mirrorMeta:  pub["/api/v2/meta"],
		mirrorShard: pub["/api/v2/readings/openai"],
	}
	for path, wantBody := range assets {
		req, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+mirrorKey)
		res, err := client.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		body, err := io.ReadAll(res.Body)
		res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != http.StatusOK || !bytes.Equal(body, wantBody) ||
			res.Header.Get("Content-Type") != "application/json; charset=utf-8" ||
			res.Header.Get("Cache-Control") != "private, no-cache" ||
			res.Header.Get("X-Content-Type-Options") != "nosniff" ||
			res.Header.Get("X-Dataset-Version") != "rev-1" ||
			res.Header.Get("X-Dataset-Generated-At") != mirrorGeneratedAt(1) ||
			res.Header.Get("ETag") != `"rev-1"` {
			t.Fatalf("200 wire %s: status=%d header=%v body=%q", path, res.StatusCode, res.Header, body)
		}

		req304, err := http.NewRequest(http.MethodGet, srv.URL+path, nil)
		if err != nil {
			t.Fatal(err)
		}
		req304.Header.Set("Authorization", "Bearer "+mirrorKey)
		req304.Header.Set("If-None-Match", `"rev-1"`)
		res304, err := client.Do(req304)
		if err != nil {
			t.Fatal(err)
		}
		body304, err := io.ReadAll(res304.Body)
		res304.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		_, hasCT := res304.Header["Content-Type"]
		if res304.StatusCode != http.StatusNotModified || len(body304) != 0 || hasCT ||
			res304.Header.Get("Cache-Control") != "private, no-cache" ||
			res304.Header.Get("X-Content-Type-Options") != "nosniff" ||
			res304.Header.Get("X-Dataset-Version") != "rev-1" ||
			res304.Header.Get("X-Dataset-Generated-At") != mirrorGeneratedAt(1) ||
			res304.Header.Get("ETag") != `"rev-1"` {
			t.Fatalf("304 wire %s: status=%d hasCT=%v header=%v body=%q", path, res304.StatusCode, hasCT, res304.Header, body304)
		}
	}
}

// Readers during refreshes, failed ones included, see one whole snapshot each: its bytes and its headers agree.
func TestProvimuxReadingsMirrorConcurrentRefresh(t *testing.T) {
	f := newMirrorFixture(t, mirrorYAML)
	f.refresh()
	const revisions = 12
	done := make(chan struct{})
	var readers sync.WaitGroup
	for _, path := range []string{mirrorMeta, mirrorShard, mirrorMeta, mirrorShard} {
		readers.Go(func() {
			for {
				rec := f.get(path, mirrorKey)
				var rev int
				if _, err := fmt.Sscanf(rec.Header().Get("X-Dataset-Version"), "rev-%d", &rev); err != nil || rev < 1 || rev > revisions {
					t.Errorf("%s: %d %q", path, rec.Code, rec.Header().Get("X-Dataset-Version"))
					return
				}
				asset := mirrorPublication(rev)["/api/v2/meta"]
				if path == mirrorShard {
					asset = mirrorPublication(rev)["/api/v2/readings/openai"]
				}
				if rec.Code != http.StatusOK || !bytes.Equal(rec.Body.Bytes(), asset) || rec.Header().Get("X-Dataset-Generated-At") != mirrorGeneratedAt(rev) {
					t.Errorf("%s: revision %d answered %d %q", path, rev, rec.Code, rec.Body.String())
					return
				}
				select {
				case <-done:
					return
				default:
				}
			}
		})
	}
	for rev := 2; rev <= revisions; rev++ {
		f.failing = rev%3 == 0
		f.revision = rev
		if err := f.client.Refresh(context.Background()); (err != nil) != f.failing {
			t.Errorf("revision %d: %v", rev, err)
		}
	}
	close(done)
	readers.Wait()
}
