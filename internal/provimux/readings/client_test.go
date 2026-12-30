package readings

import (
	"bytes"
	"context"
	stdjson "encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
)

const testProvider = "openai"
const testModel = "Family/model:preview"

var fixtureClock = time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC) // date-safe: fixed clock for catalog snapshots

func testSnapshot(revision int) Snapshot {
	return Snapshot{3, fmt.Sprintf("rev-%d", revision),
		Instant(fixtureClock.Add(time.Duration(revision) * time.Second).Format(time.RFC3339Nano))}
}

type fakeTransport func(*http.Request) (*http.Response, error)

func (f fakeTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func respond(req *http.Request, code int, tag string, body []byte) *http.Response {
	return &http.Response{Request: req, StatusCode: code, Header: http.Header{"Etag": {tag}}, Body: io.NopCloser(bytes.NewReader(body))}
}

func testMeta(snapshot Snapshot, providers ...string) Meta {
	return Meta{snapshot, Directory{Providers: providers, PIRoutes: []PIWay{}}}
}

func testReading(id string, revision int) Reading {
	return Reading{Model: id, Name: fmt.Sprintf("rev-%d", revision), Cache: Cache{Support: "unknown"}}
}

func testProviderData(revision int) ProviderReadings {
	r := testReading(testModel, revision)
	r.Variants = []string{"variant"}
	listed := testReading("listed-only", revision)
	listed.ListingOnly = true
	return ProviderReadings{testProvider, []Reading{r, listed}}
}

func testPublication(t *testing.T, revision int) map[string][]byte {
	t.Helper()
	snapshot := testSnapshot(revision)
	return map[string][]byte{
		"/api/v3/meta":                     mustJSON(t, testMeta(snapshot, testProvider)),
		"/api/v3/readings/" + testProvider: mustJSON(t, One[ProviderReadings]{snapshot, testProviderData(revision)}),
	}
}

func newTestClient(t *testing.T, root string, transport fakeTransport) *Client {
	t.Helper()
	c, err := NewClient(Options{CacheRoot: root, Transport: transport, Now: func() time.Time { return fixtureClock }})
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestAtomicCacheAndConditionalReload(t *testing.T) {
	root := t.TempDir()
	data := testPublication(t, 1)
	var requests, conditional int
	transport := func(req *http.Request) (*http.Response, error) {
		requests++
		body, ok := data[req.URL.Path]
		if !ok || req.Method != http.MethodGet || req.URL.Host != "providers.dev" || req.URL.Scheme != "https" ||
			req.URL.RawQuery != "" || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
			t.Fatalf("unexpected catalog request %s %s", req.Method, req.URL)
		}
		if _, ok := req.Context().Deadline(); !ok {
			t.Fatal("request has no asset deadline")
		}
		tag := fmt.Sprintf("%q", req.URL.Path)
		if validator := req.Header.Get("If-None-Match"); validator != "" {
			conditional++
			if validator != tag {
				t.Fatalf("validator = %q, want %q", validator, tag)
			}
			return respond(req, http.StatusNotModified, tag, nil), nil
		}
		return respond(req, http.StatusOK, tag, body), nil
	}
	c := newTestClient(t, root, transport)
	if c.Held() != nil || c.CacheLoadError() != nil {
		t.Fatal("missing cache did not start cold")
	}
	if err := c.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "readings", "current.json")
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatalf("cache permissions: %v, %v", info, err)
	}
	entries, err := os.ReadDir(filepath.Dir(path))
	if err != nil || len(entries) != 1 || entries[0].Name() != filepath.Base(path) {
		t.Fatalf("cache directory: %v, %v", entries, err)
	}

	c = newTestClient(t, root, transport)
	held := c.Held()
	if c.CacheLoadError() != nil || held == nil || held.Snapshot() != testSnapshot(1) {
		t.Fatalf("cache did not reload: %v", c.CacheLoadError())
	}
	c.now = func() time.Time { return fixtureClock.Add(time.Minute) }
	if err := c.Refresh(t.Context()); err != nil || c.Held() != held || requests != 4 || conditional != 2 {
		t.Fatalf("conditional refresh: %v, %d requests, %d conditional", err, requests, conditional)
	}
	_, cache, err := openCache(root)
	if expected := Instant(c.now().Format(time.RFC3339Nano)); err != nil || cache.CheckedAt != expected {
		t.Fatalf("checked_at = %q, want %q, error %v", cache.CheckedAt, expected, err)
	}
	reading, ok := held.Lookup(Ref(testProvider + "/" + testModel))
	if !ok || reading.Name != "rev-1" || reading.Provider != testProvider {
		t.Fatal("reloaded model was not found verbatim")
	}
	for _, id := range []string{testModel, "variant"} {
		if got, ok := held.ResolveSent(testProvider, id); !ok || got != reading {
			t.Fatalf("sent model did not resolve: %q", id)
		}
	}
	if listed, ok := held.Lookup(Ref(testProvider + "/listed-only")); !ok || !listed.ListingOnly {
		t.Fatal("listing-only reading was not held")
	}
	if _, ok := held.ResolveSent(testProvider, "listed-only"); ok {
		t.Fatal("a listing-only model resolved as a billing identity")
	}
}

func TestRefreshRejectsMixedDataset(t *testing.T) {
	root := t.TempDir()
	before, after := testPublication(t, 1), testPublication(t, 2)
	var skew, repair bool
	var pathCount, conditionalAfterSkew int
	c := newTestClient(t, root, func(req *http.Request) (*http.Response, error) {
		resource := before[req.URL.Path]
		if skew {
			pathCount++
			if pathCount > 2 && req.Header.Get("If-None-Match") != "" {
				conditionalAfterSkew++
			}
			if req.URL.Path == "/api/v3/meta" || repair && pathCount > 2 {
				resource = after[req.URL.Path]
			} else if pathCount == 2 {
				return respond(req, http.StatusNotModified, `"old"`, nil), nil
			}
		}
		return respond(req, http.StatusOK, `"old"`, resource), nil
	})
	if err := c.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "readings", "current.json")
	onDisk, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	held := c.Held()
	skew = true
	if err := c.Refresh(t.Context()); err == nil || c.Held() != held || pathCount != 4 || conditionalAfterSkew != 0 {
		t.Fatalf("mixed dataset refresh: %v, requests %d, retry validators %d", err, pathCount, conditionalAfterSkew)
	}
	got, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(got, onDisk) {
		t.Fatalf("mixed dataset touched durable cache: %v", err)
	}
	repair, pathCount = true, 0
	if err := c.Refresh(t.Context()); err != nil || c.Held().Snapshot() != testSnapshot(2) || pathCount != 4 {
		t.Fatalf("recovering after a publication change: %v, requests %d", err, pathCount)
	}
}

func TestCorruptCacheFallsBackUnconditionally(t *testing.T) {
	for _, test := range []struct {
		name, cache string
	}{
		{"missing", ""},
		{"malformed", `{"format":1`},
		{"incomplete", string(mustJSON(t, cacheFile{Format: cacheFormat, CheckedAt: testSnapshot(1).GeneratedAt,
			Meta: asset{ETag: new(`"prior"`), Body: testPublication(t, 1)["/api/v3/meta"]}, Providers: map[string]asset{}}))},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := t.TempDir()
			if test.cache != "" {
				path := filepath.Join(root, "readings")
				if err := os.Mkdir(path, 0700); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(path, "current.json"), []byte(test.cache), 0600); err != nil {
					t.Fatal(err)
				}
			}
			valid := testPublication(t, 1)
			var n int
			client := newTestClient(t, root, func(req *http.Request) (*http.Response, error) {
				if req.Header.Get("If-None-Match") != "" {
					t.Fatal("invalid cache supplied a validator")
				}
				n++
				if n == 1 {
					return respond(req, http.StatusNotModified, "", nil), nil
				}
				return respond(req, http.StatusOK, "", valid[req.URL.Path]), nil
			})
			if client.Held() != nil || (client.CacheLoadError() != nil) != (test.cache != "") {
				t.Fatal("unexpected startup state")
			}
			if err := client.Refresh(t.Context()); err != nil || client.Held() == nil || n != 3 {
				t.Fatalf("unconditional recovery: %v, requests %d", err, n)
			}
		})
	}
}

func TestSourceWireAndVerbatimPreservation(t *testing.T) {
	root := t.TempDir()
	snapshot := testSnapshot(1)
	data := map[string][]byte{"/api/v3/meta": mustJSON(t, testMeta(snapshot, defaultProviders[:]...))}
	var models []Reading
	for i, source := range []string{"litellm", "future-catalog.v2", "  Mixed Case  ", "listing"} {
		r := testReading(fmt.Sprintf("model-%d", i), 1)
		r.Limits = Limits{
			InputWindow: &Limit{Value: new(int64(8192)), Source: source},
			MaxOutput:   &Limit{Value: new(int64(512)), Source: source},
		}
		var optional *string
		if source != "listing" {
			optional = &source
		}
		r.Price = Price{Source: optional, Rates: Rates{Text: RateTable{{Value: &Card{Input: new(2.5)}}}}}
		r.Cache = Cache{Support: "yes", ShortProfile: new("short"), Profiles: map[string]Profile{
			"short": {RetentionS: new(int64(300)), RelyOnS: new(int64(240)), Source: optional},
		}}
		models = append(models, r)
	}
	for _, id := range defaultProviders {
		data["/api/v3/readings/"+id] = mustJSON(t, One[ProviderReadings]{snapshot, ProviderReadings{id, models}})
	}
	transport := func(req *http.Request) (*http.Response, error) {
		return respond(req, http.StatusOK, "", data[req.URL.Path]), nil
	}
	c := newTestClient(t, root, transport)
	if err := c.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	check := func(t *testing.T, cat *Catalog) {
		t.Helper()
		for _, id := range defaultProviders {
			if raw, ok := cat.RawProvider(id); !ok || !bytes.Equal(raw.Body, data["/api/v3/readings/"+id]) {
				t.Fatalf("raw shard changed for %s", id)
			}
		}
		for _, want := range models {
			ref := testProvider + "/" + want.Model
			r, ok := cat.Lookup(Ref(ref))
			if !ok || !reflect.DeepEqual(r.Limits, want.Limits) || !reflect.DeepEqual(r.Price.Source, want.Price.Source) ||
				!reflect.DeepEqual(r.Cache.Profiles["short"].Source, want.Cache.Profiles["short"].Source) {
				t.Fatalf("%s lost source information: %s", ref, mustJSON(t, r))
			}
			result := Evaluate(r, Facts{At: &snapshot.GeneratedAt}, snapshot.GeneratedAt, "", false)
			if !reflect.DeepEqual(result.Limits, want.Limits.Values()) || !reflect.DeepEqual(result.Price, [4]*float64{new(2.5)}) ||
				result.RetentionS == nil || *result.RetentionS != 300 || result.RelyOnS == nil || *result.RelyOnS != 240 {
				t.Fatalf("%s evaluation: %s", ref, mustJSON(t, result))
			}
			values := cat.ValuesOf([]string{ref})
			if values.Window == nil || *values.Window != 8192 || values.MaxOutput == nil || *values.MaxOutput != 512 {
				t.Fatalf("%s limits: %+v", ref, values)
			}
		}
	}
	t.Run("refresh", func(t *testing.T) { check(t, c.Held()) })
	t.Run("disk reload", func(t *testing.T) { check(t, newTestClient(t, root, transport).Held()) })
}

func TestRefreshRejectsInvalidCandidate(t *testing.T) {
	metaPath, providerPath := "/api/v3/meta", "/api/v3/readings/"+testProvider
	type invalidCandidate struct {
		name  string
		apply func(map[string][]byte)
	}
	tests := []invalidCandidate{
		{"rollback", func(d map[string][]byte) { d[metaPath] = mustJSON(t, testMeta(testSnapshot(0), testProvider)) }},
		{"conflict", func(d map[string][]byte) {
			s := testSnapshot(1)
			s.DatasetVersion = "another"
			d[metaPath] = mustJSON(t, testMeta(s, testProvider))
		}},
		{"future snapshot", func(d map[string][]byte) { d[metaPath] = mustJSON(t, testMeta(testSnapshot(86401), testProvider)) }},
		{"contract 2", func(d map[string][]byte) {
			s := testSnapshot(2)
			s.ContractVersion = 2
			d[metaPath] = mustJSON(t, testMeta(s, testProvider))
			d[providerPath] = mustJSON(t, One[ProviderReadings]{s, testProviderData(2)})
		}},
		{"invalid provider id", func(d map[string][]byte) { d[metaPath] = mustJSON(t, testMeta(testSnapshot(2), "../bad")) }},
		{"missing promised shard", func(d map[string][]byte) { delete(d, providerPath) }},
		{"missing required name", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"name":"rev-2",`), nil, 1)
		}},
		{"null required name", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"name":"rev-2"`), []byte(`"name":null`), 1)
		}},
		{"invalid unmodeled predicate", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"cache":{`), []byte(`"price":{"billing":[{"when":{"unexpected":true},"value":"included"}]},"cache":{`), 1)
		}},
		{"dangling profile", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"cache":{"support":"unknown"}`), []byte(`"cache":{"support":"yes","regimes":[{"when":{},"value":"missing"}]}`), 1)
		}},
		{"effort update for an unlisted API", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"cache":{`), []byte(`"effort_updates":{"responses":true},"cache":{`), 1)
		}},
		{"stated retention default", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"cache":{"support":"unknown"}`), []byte(`"cache":{"support":"yes","retention":{"default":"5m","options":[{"profile":"implicit","settings":[]}]}}`), 1)
		}},
		{"listing_only stated false", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"cache":{`), []byte(`"listing_only":false,"cache":{`), 1)
		}},
		{"effort update stated false", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"cache":{`), []byte(`"apis":["chat"],"effort_updates":{"chat":false},"cache":{`), 1)
		}},
		{"limit at_least stated false", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"cache":{`), []byte(`"limits":{"input_window":{"value":1000,"source":"measured","at_least":false}},"cache":{`), 1)
		}},
		{"empty service tiers", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"cache":{`), []byte(`"service_tiers":[],"cache":{`), 1)
		}},
		{"empty variants", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"variants":["variant"]`), []byte(`"variants":[]`), 1)
		}},
		{"hits without checks", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"cache":{"support":"unknown"}`), []byte(`"cache":{"support":"yes","profiles":{"implicit":{"retention_s":300,"rely_on_s":300,"hits":3}}}`), 1)
		}},
		{"hits above checks through a client", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"cache":{"support":"unknown"}`), []byte(`"cache":{"support":"yes","profiles":{"implicit":{"retention_s":300,"rely_on_s":300,"through":{"pi":{"rely_on_s":60,"hits":4,"checks":3}}}}}`), 1)
		}},
		{"limit date not a day", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"cache":{`), []byte(`"limits":{"max_output":{"value":1000,"source":"listing","date":"soon"}},"cache":{`), 1)
		}},
	}
	for _, field := range []string{"limits.input_window", "limits.max_output", "price", "cache.profiles.implicit"} {
		values := []string{`""`, `"   "`, `"\t\n"`, "null", "123", "true", "[]", "{}"}
		if strings.HasPrefix(field, "limits.") {
			values = append(values, "omitted")
		}
		for _, value := range values {
			doc := ojson.NewDoc(testPublication(t, 2)[providerPath])
			path := "data.readings.0." + field
			if strings.HasPrefix(field, "limits.") {
				if err := doc.Set(path+".value", 1000); err != nil {
					t.Fatal(err)
				}
			}
			if value != "omitted" {
				if err := doc.SetRaw(path+".source", value); err != nil {
					t.Fatal(err)
				}
			}
			body := doc.Bytes()
			tests = append(tests, invalidCandidate{field + ".source/" + value, func(d map[string][]byte) { d[providerPath] = body }})
		}
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			data := testPublication(t, 1)
			root := t.TempDir()
			c := newTestClient(t, root, func(req *http.Request) (*http.Response, error) {
				body, ok := data[req.URL.Path]
				if !ok {
					return respond(req, http.StatusNotFound, "", nil), nil
				}
				return respond(req, http.StatusOK, "", body), nil
			})
			if err := c.Refresh(t.Context()); err != nil {
				t.Fatal(err)
			}
			held := c.Held()
			path := filepath.Join(root, "readings", "current.json")
			before, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			data = testPublication(t, 2)
			test.apply(data)
			if err := c.Refresh(t.Context()); err == nil || c.Held() != held {
				t.Fatalf("invalid candidate changed snapshot: %v", err)
			}
			if after, err := os.ReadFile(path); err != nil || !bytes.Equal(after, before) {
				t.Fatalf("invalid candidate changed disk cache: %v", err)
			}
		})
	}
}

func TestDirectoryWithdrawalAndEmptyListing(t *testing.T) {
	revision := 1
	c := newTestClient(t, "", func(req *http.Request) (*http.Response, error) {
		if revision == 3 && req.URL.Path == "/api/v3/meta" {
			return respond(req, http.StatusOK, "", mustJSON(t, testMeta(testSnapshot(revision), "unrequested"))), nil
		}
		if revision == 3 {
			t.Fatalf("requested a removed or unselected provider: %s", req.URL)
		}
		if revision == 2 && req.URL.Path == "/api/v3/readings/"+testProvider {
			data := ProviderReadings{testProvider, []Reading{}}
			return respond(req, http.StatusOK, "", mustJSON(t, One[ProviderReadings]{testSnapshot(revision), data})), nil
		}
		return respond(req, http.StatusOK, "", testPublication(t, revision)[req.URL.Path]), nil
	})
	advance := func() *Catalog {
		t.Helper()
		if err := c.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		revision++
		return c.Held()
	}
	first, empty, absent := advance(), advance(), advance()
	if readings, ok := first.Readings(testProvider); !ok || len(readings) != 2 {
		t.Fatal("held readings did not survive refresh")
	}
	if readings, ok := empty.Readings(testProvider); !ok || readings == nil || len(readings) != 0 {
		t.Fatal("present empty readings did not survive refresh")
	}
	if readings, ok := absent.Readings(testProvider); ok || readings != nil {
		t.Fatal("withdrawn provider still present")
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	var n int
	c := newTestClient(t, "", func(req *http.Request) (*http.Response, error) {
		n++
		res := respond(req, http.StatusFound, "", nil)
		res.Header.Set("Location", "https://example.invalid/api/v3/meta")
		return res, nil
	})
	if err := c.Refresh(t.Context()); err == nil || c.Held() != nil || n != 1 {
		t.Fatalf("redirect: %v, requests %d", err, n)
	}
}

func TestConcurrentSnapshots(t *testing.T) {
	root := t.TempDir()
	revisions := make([]map[string][]byte, 17)
	for i := 1; i < len(revisions); i++ {
		revisions[i] = testPublication(t, i)
	}
	revision := 0 // accessed by the refreshing goroutine alone
	client := newTestClient(t, root, func(req *http.Request) (*http.Response, error) {
		if req.URL.Path == "/api/v3/meta" {
			revision++
		}
		return respond(req, http.StatusOK, "", revisions[revision][req.URL.Path]), nil
	})
	if err := client.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	read := func(cat *Catalog) bool {
		r, ok := cat.Lookup(Ref(testProvider + "/" + testModel))
		readings, listed := cat.Readings(testProvider)
		return ok && listed && len(readings) == 2 && r.Name == cat.Snapshot().DatasetVersion && rawAgrees(cat)
	}
	old := client.Held()
	done := make(chan struct{})
	var running, ready sync.WaitGroup
	const readers = 8
	running.Add(readers + 1)
	ready.Add(readers + 1)
	for range readers {
		go func() {
			defer running.Done()
			current := client.Held()
			ready.Done()
			for {
				if !read(current) || !read(client.Held()) {
					t.Error("observed an internally inconsistent snapshot")
					return
				}
				select {
				case <-done:
					return
				default:
				}
			}
		}()
	}
	go func() {
		defer running.Done()
		ready.Done()
		for {
			_, file, err := openCache(root)
			if err != nil || file.Format != cacheFormat {
				t.Errorf("observed incomplete cache: %v", err)
				return
			}
			if _, err := file.catalog(client.wanted, fixtureClock); err != nil {
				t.Errorf("observed mismatched cache: %v", err)
				return
			}
			select {
			case <-done:
				return
			default:
			}
		}
	}()
	ready.Wait()
	for range len(revisions) - 2 {
		if err := client.Refresh(t.Context()); err != nil {
			t.Error(err)
			break
		}
	}
	close(done)
	running.Wait()
	if !read(old) || old.Snapshot() != testSnapshot(1) || client.Held().Snapshot() != testSnapshot(len(revisions)-1) {
		t.Fatal("snapshot swap changed a borrowed snapshot or failed to advance")
	}
}

func TestConcurrentRefreshCancellation(t *testing.T) {
	data := testPublication(t, 1)
	firstRequest := make(chan struct{})
	sendResponse := make(chan struct{})
	c := newTestClient(t, "", func(req *http.Request) (*http.Response, error) {
		if strings.HasSuffix(req.URL.Path, "/meta") {
			close(firstRequest)
			<-sendResponse
		}
		return respond(req, http.StatusOK, "", data[req.URL.Path]), nil
	})
	first := make(chan error, 1)
	go func() { first <- c.Refresh(t.Context()) }()
	<-firstRequest
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if err := c.Refresh(ctx); err != context.Canceled {
		t.Errorf("canceled concurrent refresh = %v", err)
	}
	close(sendResponse)
	if err := <-first; err != nil || c.Held() == nil {
		t.Fatalf("shared refresh failed: %v", err)
	}
}

func TestWirePreservesNullEmptyAndZero(t *testing.T) {
	r := testReading(testModel, 1)
	r.Modalities.Input = []string{}
	r.Price.Text = RateTable{{When: When{Equalities: Equalities{Batch: new(false)}}, Value: &Card{
		CacheWrite: map[string]*float64{"reported": new(0.0), "unknown": nil}, Input: new(0.0),
	}}}
	r.Cache.Retention = &Retention{UnstatedDefault: true, Options: []RetentionOption{{Profile: "implicit", Settings: []Setting{}}}}
	body := mustJSON(t, r)
	got, err := decode[Reading](body)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r, got) || !reflect.DeepEqual(object(t, r), object(t, got)) {
		t.Fatal("round-trip changed the reading")
	}
	for _, literal := range []string{`"modalities":{"input":[]}`, `"batch":false`, `"input":0`, `"reported":0`, `"unknown":null`, `"default":null`} {
		if !bytes.Contains(body, []byte(literal)) {
			t.Errorf("encoded reading missing %s", literal)
		}
	}
	for _, absent := range []string{`"service_tier"`, `"limits"`} {
		if bytes.Contains(body, []byte(absent)) {
			t.Fatalf("absent %s was encoded", absent)
		}
	}
}

func TestCacheReloadUsesUTCClock(t *testing.T) {
	root := t.TempDir()
	data := testPublication(t, 23*3600)
	c := newTestClient(t, root, func(req *http.Request) (*http.Response, error) {
		return respond(req, http.StatusOK, "", data[req.URL.Path]), nil
	})
	if err := c.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	local := fixtureClock.In(time.FixedZone("west", -8*3600))
	reloaded, err := NewClient(Options{CacheRoot: root, Now: func() time.Time { return local }})
	if err != nil {
		t.Fatal(err)
	}
	if reloaded.CacheLoadError() != nil || reloaded.Held() == nil || reloaded.Held().Snapshot() != c.Held().Snapshot() {
		t.Fatalf("reload with offset clock: %v", reloaded.CacheLoadError())
	}
}

// rawAgrees reports whether a catalog's raw assets are the publication it was built from.
func rawAgrees(cat *Catalog) bool {
	meta, held := cat.RawMeta()
	shard, listed := cat.RawProvider(testProvider)
	if !held || !listed {
		return false
	}
	m, errMeta := decode[Meta](meta.Body)
	s, errShard := decode[One[ProviderReadings]](shard.Body)
	return errMeta == nil && errShard == nil && m.Snapshot == cat.Snapshot() && s.Meta == cat.Snapshot()
}

// The assets the readings mirror serves: copies of exactly what was validated, kept with their snapshot.
func TestRawAssets(t *testing.T) {
	metaPath, providerPath := "/api/v3/meta", "/api/v3/readings/"+testProvider
	tags := map[string]string{metaPath: `"meta-1"`, providerPath: `W/"shard-1"`}
	data := testPublication(t, 1)
	failing := false
	transport := func(req *http.Request) (*http.Response, error) {
		tag := tags[req.URL.Path]
		switch {
		case failing:
			return respond(req, http.StatusInternalServerError, "", nil), nil
		case req.Header.Get("If-None-Match") == tag:
			return respond(req, http.StatusNotModified, tag, nil), nil
		}
		return respond(req, http.StatusOK, tag, data[req.URL.Path]), nil
	}
	// verbatim reports whether cat holds the asset at path as it was served, validator included.
	verbatim := func(cat *Catalog, path string) bool {
		raw, ok := cat.RawMeta()
		if path != metaPath {
			raw, ok = cat.RawProvider(strings.TrimPrefix(path, "/api/v3/readings/"))
		}
		return ok && bytes.Equal(raw.Body, data[path]) && raw.ETag != nil && *raw.ETag == tags[path]
	}
	refreshed := func(t *testing.T, root string) *Client {
		t.Helper()
		c := newTestClient(t, root, transport)
		if err := c.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		return c
	}

	t.Run("held verbatim", func(t *testing.T) {
		held := refreshed(t, "").Held()
		if !verbatim(held, metaPath) || !verbatim(held, providerPath) {
			t.Fatal("raw assets differ from what was served")
		}
		for _, id := range []string{"anthropic", "not-in-the-set", "../bad", ""} {
			if _, ok := held.RawProvider(id); ok {
				t.Fatalf("holds a raw asset for %q", id)
			}
		}
		built, err := BuildCatalog(testSnapshot(1), testProviderData(1))
		if err != nil {
			t.Fatal(err)
		}
		for _, cat := range []*Catalog{nil, built} {
			_, meta := cat.RawMeta()
			_, provider := cat.RawProvider(testProvider)
			if meta || provider {
				t.Fatal("a catalog without received assets reports one")
			}
		}
	})

	t.Run("copies", func(t *testing.T) {
		root := t.TempDir()
		live := refreshed(t, root)
		loaded := newTestClient(t, root, transport)
		for _, c := range []*Client{live, loaded} {
			held := c.Held()
			raw, _ := held.RawMeta()
			grown := append(raw.Body, '!')
			grown[0] = '!'
			c.file.Meta.Body[0] = '!'
			*c.file.Meta.ETag = `"changed"`
			c.file.Providers[testProvider].Body[0] = '!'
			if !verbatim(held, metaPath) || !verbatim(held, providerPath) {
				t.Fatal("a raw asset shares memory with the cache file or a reader")
			}
		}
	})

	t.Run("only validated providers", func(t *testing.T) {
		root := t.TempDir()
		intruder := cacheFile{Format: cacheFormat, CheckedAt: testSnapshot(1).GeneratedAt, Meta: asset{Body: data[metaPath]},
			Providers: map[string]asset{testProvider: {Body: data[providerPath]}, "intruder": {Body: data[providerPath]}}}
		if err := intruder.write(filepath.Join(root, "readings", "current.json")); err != nil {
			t.Fatal(err)
		}
		if c := newTestClient(t, root, transport); c.CacheLoadError() == nil || c.Held() != nil {
			t.Fatal("a cache with an unvalidated provider key was held")
		}
		listed := testPublication(t, 2)
		listed[metaPath] = mustJSON(t, testMeta(testSnapshot(2), testProvider, "unrequested"))
		c := newTestClient(t, "", func(req *http.Request) (*http.Response, error) {
			if strings.HasSuffix(req.URL.Path, "/unrequested") {
				t.Error("fetched a provider outside the gateway's set")
			}
			return respond(req, http.StatusOK, "", listed[req.URL.Path]), nil
		})
		if err := c.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		if _, ok := c.Held().RawProvider("unrequested"); ok || !rawAgrees(c.Held()) {
			t.Fatal("raw providers are not exactly the validated ones")
		}
	})

	t.Run("kept with their snapshot", func(t *testing.T) {
		c := refreshed(t, "")
		held := c.Held()
		if err := c.Refresh(t.Context()); err != nil || c.Held() != held || !verbatim(held, metaPath) || !verbatim(held, providerPath) {
			t.Fatalf("unchanged round: %v", err)
		}
		failing = true
		t.Cleanup(func() { failing = false })
		if err := c.Refresh(t.Context()); err == nil || c.Held() != held || !verbatim(held, metaPath) || !verbatim(held, providerPath) {
			t.Fatalf("failed round: %v", err)
		}
		cold := newTestClient(t, "", transport)
		if err := cold.Refresh(t.Context()); err == nil {
			t.Fatal("failed round reported success")
		}
		if _, ok := cold.Held().RawMeta(); ok {
			t.Fatal("a cold client holds raw meta")
		}
	})
}

func TestValidProvider(t *testing.T) {
	for id, want := range map[string]bool{
		"a": true, "0": true, "a.b": true, "a_b": true, "a-b": true, "openai-codex": true,
		"": false, "A": false, "Openai": false, ".a": false, "_a": false, "-a": false,
		"a/b": false, "../bad": false, "a b": false, "é": false, "a\x00": false,
	} {
		if got := ValidProvider(id); got != want {
			t.Errorf("ValidProvider(%q) = %v, want %v", id, got, want)
		}
	}
}

// An ETag is kept only in a form If-None-Match can send back. Anything else is dropped: never sent, never stored
// for the mirror.
func TestValidator(t *testing.T) {
	if validator(nil) != "" {
		t.Fatal("nil tag kept")
	}
	for tag, want := range map[string]string{
		`"abc"`: `"abc"`, `W/"abc"`: `W/"abc"`, `""`: `""`, `"é"`: `"é"`,
		"": "", `abc`: "", `W/abc`: "", `w/"abc"`: "", `"abc`: "", `abc"`: "", `"`: "",
		`"a"b"`: "", `"a b"`: "", "\"a\tb\"": "", "\"a\x00b\"": "", "\"a\x7fb\"": "",
		"\"\xe9\"": "", "W/\"\xe9\"": "",
	} {
		if got := validator(&tag); got != want {
			t.Errorf("validator(%q) = %q, want %q", tag, got, want)
		}
	}
	for _, tag := range []string{`"é"`, `"a<b&c>"`} {
		root := t.TempDir()
		data := testPublication(t, 1)
		c := newTestClient(t, root, func(req *http.Request) (*http.Response, error) {
			return respond(req, http.StatusOK, tag, data[req.URL.Path]), nil
		})
		if err := c.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		restarted := newTestClient(t, root, nil)
		if restarted.CacheLoadError() != nil || restarted.Held() == nil {
			t.Fatalf("restart for ETag %q failed: %v", tag, restarted.CacheLoadError())
		}
		if raw, ok := restarted.Held().RawMeta(); !ok || raw.ETag == nil || *raw.ETag != tag {
			t.Fatalf("restarted meta ETag = %v, want %q", raw.ETag, tag)
		}
		if raw, ok := restarted.Held().RawProvider(testProvider); !ok || raw.ETag == nil || *raw.ETag != tag {
			t.Fatalf("restarted provider ETag = %v, want %q", raw.ETag, tag)
		}
	}
	for header, want := range map[string]*string{`W/"weak"`: new(`W/"weak"`), "unquoted": nil, "\"a\tb\"": nil, "": nil} {
		data := testPublication(t, 1)
		c := newTestClient(t, "", func(req *http.Request) (*http.Response, error) {
			return respond(req, http.StatusOK, header, data[req.URL.Path]), nil
		})
		if err := c.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		raw, ok := c.Held().RawMeta()
		if !ok || (raw.ETag == nil) != (want == nil) || raw.ETag != nil && *raw.ETag != *want {
			t.Errorf("ETag %q stored as %v", header, raw.ETag)
		}
	}
}

// A body over maxAssetBytes is an invalid response, never a network failure, and is never held.
func TestOversizedAsset(t *testing.T) {
	for size, oversized := range map[int]bool{maxAssetBytes: false, maxAssetBytes + 1: true} {
		if _, err := readBounded(bytes.NewReader(make([]byte, size)), maxAssetBytes); errors.Is(err, errOversized) != oversized {
			t.Fatalf("%d bytes: %v", size, err)
		}
	}
	data := testPublication(t, 1)
	providerPath := "/api/v3/readings/" + testProvider
	data[providerPath] = append(bytes.Repeat([]byte(" "), maxAssetBytes), data[providerPath]...)
	c := newTestClient(t, "", func(req *http.Request) (*http.Response, error) {
		return respond(req, http.StatusOK, "", data[req.URL.Path]), nil
	})
	err := c.Refresh(t.Context())
	var fetchErr *FetchError
	if !errors.As(err, &fetchErr) || fetchErr.Category != FailureResponse || !errors.Is(err, errOversized) || c.Held() != nil {
		t.Fatalf("oversized shard: %v", err)
	}
}

func indentJSONWithNewline(t *testing.T, v any) []byte {
	t.Helper()
	b, err := stdjson.MarshalIndent(v, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	return append(b, '\n')
}

func TestDiskCacheLosslessRaw(t *testing.T) {
	metaPath := "/api/v3/meta"
	shardPath := "/api/v3/readings/" + testProvider
	snap := testSnapshot(1)
	indentedMeta := indentJSONWithNewline(t, testMeta(snap, testProvider))
	indentedShard := indentJSONWithNewline(t, One[ProviderReadings]{snap, testProviderData(1)})

	t.Run("indented JSON with trailing newline survives restart, 304, and outage", func(t *testing.T) {
		root := t.TempDir()
		metaTag, shardTag := `"meta-indented"`, `"shard-indented"`
		mode := "ok"
		transport := func(req *http.Request) (*http.Response, error) {
			switch mode {
			case "fail":
				return respond(req, http.StatusServiceUnavailable, "", nil), nil
			case "304":
				wantTag := shardTag
				if req.URL.Path == metaPath {
					wantTag = metaTag
				}
				if got := req.Header.Get("If-None-Match"); got != wantTag {
					t.Fatalf("%s If-None-Match = %q, want %q", req.URL.Path, got, wantTag)
				}
				return respond(req, http.StatusNotModified, wantTag, nil), nil
			default:
				if req.URL.Path == metaPath {
					return respond(req, http.StatusOK, metaTag, indentedMeta), nil
				}
				return respond(req, http.StatusOK, shardTag, indentedShard), nil
			}
		}

		assertExact := func(cat *Catalog) {
			t.Helper()
			if cat == nil {
				t.Fatal("held catalog is nil")
			}
			m, ok := cat.RawMeta()
			if !ok || !bytes.Equal(m.Body, indentedMeta) || m.ETag == nil || *m.ETag != metaTag {
				t.Fatalf("RawMeta mismatch: ok=%v etag=%v len=%d want=%d", ok, m.ETag, len(m.Body), len(indentedMeta))
			}
			s, ok := cat.RawProvider(testProvider)
			if !ok || !bytes.Equal(s.Body, indentedShard) || s.ETag == nil || *s.ETag != shardTag {
				t.Fatalf("RawProvider mismatch: ok=%v etag=%v len=%d want=%d", ok, s.ETag, len(s.Body), len(indentedShard))
			}
		}

		c1 := newTestClient(t, root, transport)
		if err := c1.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		assertExact(c1.Held())

		// Restart reloads exact bytes and strong ETag.
		c2 := newTestClient(t, root, transport)
		if c2.CacheLoadError() != nil {
			t.Fatalf("restart CacheLoadError: %v", c2.CacheLoadError())
		}
		assertExact(c2.Held())

		// Upstream 304 Not Modified preserves exact bytes and strong ETag across another restart.
		mode = "304"
		c2.now = func() time.Time { return fixtureClock.Add(time.Minute) }
		if err := c2.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		assertExact(c2.Held())

		c3 := newTestClient(t, root, transport)
		if c3.CacheLoadError() != nil {
			t.Fatalf("post-304 restart CacheLoadError: %v", c3.CacheLoadError())
		}
		assertExact(c3.Held())

		// Subsequent failed refresh / outage keeps exact bytes and strong ETag in memory and on disk.
		mode = "fail"
		if err := c3.Refresh(t.Context()); err == nil {
			t.Fatal("expected refresh failure during outage")
		}
		assertExact(c3.Held())

		c4 := newTestClient(t, root, transport)
		if c4.CacheLoadError() != nil {
			t.Fatalf("post-outage restart CacheLoadError: %v", c4.CacheLoadError())
		}
		assertExact(c4.Held())
	})

	t.Run("compact JSON omits raw", func(t *testing.T) {
		root := t.TempDir()
		compact := testPublication(t, 1)
		c := newTestClient(t, root, func(req *http.Request) (*http.Response, error) {
			return respond(req, http.StatusOK, `"compact-tag"`, compact[req.URL.Path]), nil
		})
		if err := c.Refresh(t.Context()); err != nil {
			t.Fatal(err)
		}
		disk, err := os.ReadFile(filepath.Join(root, "readings", "current.json"))
		if err != nil {
			t.Fatal(err)
		}
		var rawDoc struct {
			Format    int                       `json:"format"`
			Meta      map[string]any            `json:"meta"`
			Providers map[string]map[string]any `json:"providers"`
		}
		if err := stdjson.Unmarshal(disk, &rawDoc); err != nil {
			t.Fatal(err)
		}
		if rawDoc.Format != cacheFormat {
			t.Fatalf("format = %d, want %d", rawDoc.Format, cacheFormat)
		}
		if _, hasRaw := rawDoc.Meta["raw"]; hasRaw {
			t.Fatal("compact meta unexpectedly wrote raw field")
		}
		if _, hasRaw := rawDoc.Providers[testProvider]["raw"]; hasRaw {
			t.Fatal("compact provider unexpectedly wrote raw field")
		}
	})

	// A format 1 cache holds /api/v2 assets: it is refused, never read or kept, and the next round fetches
	// unconditionally and replaces it.
	t.Run("format 1 cache is refused and replaced", func(t *testing.T) {
		root := t.TempDir()
		path := filepath.Join(root, "readings", "current.json")
		v2 := cacheFile{
			Format:    1,
			CheckedAt: snap.GeneratedAt,
			Meta:      asset{ETag: new(`"v2-meta"`), Body: testPublication(t, 1)[metaPath]},
			Providers: map[string]asset{testProvider: {ETag: new(`"v2-shard"`), Body: testPublication(t, 1)[shardPath]}},
		}
		if err := v2.write(path); err != nil {
			t.Fatal(err)
		}
		var conditional bool
		c := newTestClient(t, root, func(req *http.Request) (*http.Response, error) {
			conditional = conditional || req.Header.Get("If-None-Match") != ""
			if req.URL.Path == metaPath {
				return respond(req, http.StatusOK, `"fresh-meta"`, indentedMeta), nil
			}
			return respond(req, http.StatusOK, `"fresh-shard"`, indentedShard), nil
		})
		if c.CacheLoadError() == nil || c.Held() != nil {
			t.Fatalf("format 1 cache was held: %v", c.CacheLoadError())
		}
		if err := c.Refresh(t.Context()); err != nil || conditional {
			t.Fatalf("refresh after a refused cache: %v, conditional %v", err, conditional)
		}
		_, file, err := openCache(root)
		if err != nil || file.Format != cacheFormat {
			t.Fatalf("replaced cache: format %d, %v", file.Format, err)
		}
		entries, err := os.ReadDir(filepath.Dir(path))
		if err != nil || len(entries) != 1 || entries[0].Name() != "current.json" {
			t.Fatalf("cache directory after replacement: %v, %v", entries, err)
		}
	})

	t.Run("hand-edited cache strips unquoted or malformed ETag", func(t *testing.T) {
		root := t.TempDir()
		compact := testPublication(t, 1)
		edited := cacheFile{
			Format:    cacheFormat,
			CheckedAt: snap.GeneratedAt,
			Meta:      asset{ETag: new(`unquoted`), Body: compact[metaPath]},
			Providers: map[string]asset{testProvider: {ETag: new(`"bad space"`), Body: compact[shardPath]}},
		}
		if err := edited.write(filepath.Join(root, "readings", "current.json")); err != nil {
			t.Fatal(err)
		}
		c := newTestClient(t, root, nil)
		if c.CacheLoadError() != nil || c.Held() == nil {
			t.Fatalf("hand-edited cache load failed: %v", c.CacheLoadError())
		}
		if m, ok := c.Held().RawMeta(); !ok || m.ETag != nil {
			t.Fatalf("meta ETag = %v, want nil", m.ETag)
		}
		if s, ok := c.Held().RawProvider(testProvider); !ok || s.ETag != nil {
			t.Fatalf("provider ETag = %v, want nil", s.ETag)
		}
	})

	t.Run("oversized raw field in cache wraps errOversized", func(t *testing.T) {
		root := t.TempDir()
		compact := testPublication(t, 1)
		oversized := cacheFile{
			Format:    cacheFormat,
			CheckedAt: snap.GeneratedAt,
			Meta:      asset{Body: compact[metaPath], Raw: make([]byte, maxAssetBytes+1)},
			Providers: map[string]asset{testProvider: {Body: compact[shardPath]}},
		}
		data, err := stdjson.Marshal(oversized)
		if err != nil {
			t.Fatal(err)
		}
		dir := filepath.Join(root, "readings")
		if err := os.MkdirAll(dir, 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "current.json"), data, 0600); err != nil {
			t.Fatal(err)
		}
		c := newTestClient(t, root, nil)
		if !errors.Is(c.CacheLoadError(), errOversized) || c.Held() != nil {
			t.Fatalf("oversized raw cache: err=%v held=%v", c.CacheLoadError(), c.Held())
		}
	})

	t.Run("multi-provider trailing-newline cache over 31 MiB survives restart", func(t *testing.T) {
		root := t.TempDir()
		metaBody := append(mustJSON(t, testMeta(snap, defaultProviders[:]...)), '\n')
		metaTag := `"meta-large"`
		padding := strings.Repeat("x", 1630*1024)
		shardBodies := make(map[string][]byte, len(defaultProviders))
		shardTags := make(map[string]string, len(defaultProviders))
		totalLogical := int64(len(metaBody))
		for _, id := range defaultProviders {
			r := testReading(testModel, 1)
			r.Name = padding
			pr := ProviderReadings{Provider: id, Readings: []Reading{r}}
			body := append(mustJSON(t, One[ProviderReadings]{snap, pr}), '\n')
			shardBodies[id] = body
			shardTags[id] = fmt.Sprintf("%q", "etag-"+id)
			totalLogical += int64(len(body))
		}
		if totalLogical <= 31<<20 || totalLogical >= maxCacheBytes {
			t.Fatalf("unexpected totalLogical=%d", totalLogical)
		}

		c1 := newTestClient(t, root, func(req *http.Request) (*http.Response, error) {
			if req.URL.Path == metaPath {
				return respond(req, http.StatusOK, metaTag, metaBody), nil
			}
			id := strings.TrimPrefix(req.URL.Path, "/api/v3/readings/")
			body, ok := shardBodies[id]
			if !ok {
				t.Fatalf("unexpected provider request %s", req.URL.Path)
			}
			return respond(req, http.StatusOK, shardTags[id], body), nil
		})
		if err := c1.Refresh(t.Context()); err != nil {
			t.Fatalf("large multi-provider Refresh failed: %v", err)
		}
		info, err := os.Stat(filepath.Join(root, "readings", "current.json"))
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() <= maxCacheBytes {
			t.Fatalf("expected serialized current.json > %d bytes due to base64 raw, got %d", maxCacheBytes, info.Size())
		}

		c2 := newTestClient(t, root, nil)
		if c2.CacheLoadError() != nil || c2.Held() == nil {
			t.Fatalf("large multi-provider restart failed: %v", c2.CacheLoadError())
		}
		m, ok := c2.Held().RawMeta()
		if !ok || !bytes.Equal(m.Body, metaBody) || m.ETag == nil || *m.ETag != metaTag {
			t.Fatalf("restarted meta mismatch: ok=%v etag=%v", ok, m.ETag)
		}
		for _, id := range defaultProviders {
			s, ok := c2.Held().RawProvider(id)
			if !ok || !bytes.Equal(s.Body, shardBodies[id]) || s.ETag == nil || *s.ETag != shardTags[id] {
				t.Fatalf("restarted provider %s mismatch: ok=%v etag=%v len=%d want=%d", id, ok, s.ETag, len(s.Body), len(shardBodies[id]))
			}
		}

		overLogical := cacheFile{
			Format:    cacheFormat,
			CheckedAt: snap.GeneratedAt,
			Meta:      asset{Body: make([]byte, maxCacheBytes+1)},
			Providers: map[string]asset{},
		}
		if err := overLogical.write(filepath.Join(root, "readings", "over.json")); err == nil {
			t.Fatal("expected write error for logical bytes exceeding maxCacheBytes")
		}
	})
}
