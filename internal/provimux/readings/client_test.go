package readings

import (
	"bytes"
	"context"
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
)

const testProvider = "openai"
const testModel = "Family/model:preview"

var fixtureClock = time.Date(2026, 12, 5, 0, 0, 0, 0, time.UTC) // date-safe: fixed clock for catalog snapshots

func testSnapshot(revision int) Snapshot {
	return Snapshot{2, fmt.Sprintf("rev-%d", revision),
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
	return Reading{
		Provider: testProvider, Model: id, Name: fmt.Sprintf("rev-%d", revision), Entry: true,
		PI: []Pair{}, Offers: []Offer{}, APIs: map[string]API{},
		Controls: map[string]Control{
			"cache.retention": {Support: "unknown", Default: Table[*string]{}},
			"service_tier":    {Support: "unknown", Default: Table[*string]{}},
		},
		Cache: Cache{Support: "unknown", Profiles: map[string]Profile{}, Regimes: CacheTable{}},
		Pricing: Pricing{
			Rates:   Rates{Text: RateTable{}, Other: []Meter{}, Withheld: []Withheld{}},
			Billing: Table[*string]{}, Conditions: []string{},
		},
	}
}

func testProviderData(revision int) ProviderReadings {
	r := testReading(testModel, revision)
	r.Offers = []Offer{
		{ID: "listed-id", Entry: &EntryLink{testProvider, testModel}, Position: 0,
			Aliases: []string{"alias"}, Variants: []string{"variant"}, Plans: []string{}},
	}
	return ProviderReadings{testProvider, &Listing{Basis: "listed"}, []Reading{r}}
}

func testPublication(t *testing.T, revision int) map[string][]byte {
	t.Helper()
	snapshot := testSnapshot(revision)
	return map[string][]byte{
		"/api/v2/meta":                     mustJSON(t, testMeta(snapshot, testProvider)),
		"/api/v2/readings/" + testProvider: mustJSON(t, One[ProviderReadings]{snapshot, testProviderData(revision)}),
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
	ref := Ref(testProvider + "/" + testModel)
	if ref.EntryPath() != "/api/v2/entries/openai/Family%2Fmodel:preview" {
		t.Fatalf("entry path = %q", ref.EntryPath())
	}
	reading, ok := held.Lookup(ref)
	if !ok || reading.Name != "rev-1" {
		t.Fatal("reloaded model was not found verbatim")
	}
	for _, id := range []string{"listed-id", "alias", "variant"} {
		if got, ok := held.ResolveOffer(testProvider, id); !ok || got != reading {
			t.Fatalf("offer did not resolve: %q", id)
		}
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
			if req.URL.Path == "/api/v2/meta" || repair && pathCount > 2 {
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
		{"incomplete", string(mustJSON(t, cacheFile{Format: 1, CheckedAt: testSnapshot(1).GeneratedAt,
			Meta: asset{ETag: new(`"prior"`), Body: testPublication(t, 1)["/api/v2/meta"]}, Providers: map[string]asset{}}))},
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

func TestRefreshRejectsInvalidCandidate(t *testing.T) {
	metaPath, providerPath := "/api/v2/meta", "/api/v2/readings/"+testProvider
	for _, test := range []struct {
		name  string
		apply func(map[string][]byte)
	}{
		{"rollback", func(d map[string][]byte) { d[metaPath] = mustJSON(t, testMeta(testSnapshot(0), testProvider)) }},
		{"conflict", func(d map[string][]byte) {
			s := testSnapshot(1)
			s.DatasetVersion = "another"
			d[metaPath] = mustJSON(t, testMeta(s, testProvider))
		}},
		{"future snapshot", func(d map[string][]byte) { d[metaPath] = mustJSON(t, testMeta(testSnapshot(86401), testProvider)) }},
		{"wrong version", func(d map[string][]byte) {
			s := testSnapshot(2)
			s.ContractVersion = 1
			d[metaPath] = mustJSON(t, testMeta(s, testProvider))
		}},
		{"invalid provider id", func(d map[string][]byte) { d[metaPath] = mustJSON(t, testMeta(testSnapshot(2), "../bad")) }},
		{"missing promised shard", func(d map[string][]byte) { delete(d, providerPath) }},
		{"missing required entry bool", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"entry":true,`), nil, 1)
		}},
		{"invalid unmodeled predicate", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"billing":[]`), []byte(`"billing":[{"when":{"unexpected":true},"value":"included"}]`), 1)
		}},
		{"null required array", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"pi":[]`), []byte(`"pi":null`), 1)
		}},
		{"dangling profile", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"regimes":[]`), []byte(`"regimes":[{"when":{},"value":"missing"}]`), 1)
		}},
		{"missing vendor position", func(d map[string][]byte) {
			d[providerPath] = bytes.Replace(d[providerPath], []byte(`"position":0`), []byte(`"position":1`), 1)
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			data := testPublication(t, 1)
			c := newTestClient(t, "", func(req *http.Request) (*http.Response, error) {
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
			data = testPublication(t, 2)
			test.apply(data)
			if err := c.Refresh(t.Context()); err == nil || c.Held() != held {
				t.Fatalf("invalid candidate changed snapshot: %v", err)
			}
		})
	}
}

func TestDirectoryWithdrawalAndEmptyListing(t *testing.T) {
	revision := 1
	c := newTestClient(t, "", func(req *http.Request) (*http.Response, error) {
		if revision == 3 && req.URL.Path == "/api/v2/meta" {
			return respond(req, http.StatusOK, "", mustJSON(t, testMeta(testSnapshot(revision), "unrequested"))), nil
		}
		if revision == 3 {
			t.Fatalf("requested a removed or unselected provider: %s", req.URL)
		}
		if revision == 2 && req.URL.Path == "/api/v2/readings/"+testProvider {
			data := ProviderReadings{testProvider, &Listing{Basis: "listed"}, []Reading{}}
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
	if offers, ok := first.Offers(testProvider); !ok || len(offers) != 1 {
		t.Fatal("held offers did not survive refresh")
	}
	if offers, ok := empty.Offers(testProvider); !ok || offers == nil || len(offers) != 0 {
		t.Fatal("present empty listing did not survive refresh")
	}
	if offers, ok := absent.Offers(testProvider); ok || offers != nil {
		t.Fatal("withdrawn listing still present")
	}
}

func TestRedirectIsNotFollowed(t *testing.T) {
	var n int
	c := newTestClient(t, "", func(req *http.Request) (*http.Response, error) {
		n++
		res := respond(req, http.StatusFound, "", nil)
		res.Header.Set("Location", "https://example.invalid/api/v2/meta")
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
		if req.URL.Path == "/api/v2/meta" {
			revision++
		}
		return respond(req, http.StatusOK, "", revisions[revision][req.URL.Path]), nil
	})
	if err := client.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	read := func(cat *Catalog) bool {
		r, ok := cat.Lookup(Ref(testProvider + "/" + testModel))
		offers, listed := cat.Offers(testProvider)
		return ok && listed && len(offers) == 1 && r.Name == cat.Snapshot().DatasetVersion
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
			if err != nil || file.Format != 1 {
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
	r.Pricing.Rates.Text = RateTable{{When: When{Equalities: Equalities{Batch: new(false)}}, Value: &Card{
		CacheWrite: map[string]*float64{"reported": new(0.0), "unknown": nil}, Input: new(0.0),
	}}}
	body := mustJSON(t, r)
	got, err := decode[Reading](body)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(r, got) || !reflect.DeepEqual(object(t, r), object(t, got)) {
		t.Fatal("round-trip changed the reading")
	}
	for _, literal := range []string{`"input":[]`, `"output":null`, `"batch":false`, `"input":0`, `"reported":0`, `"unknown":null`} {
		if !bytes.Contains(body, []byte(literal)) {
			t.Errorf("encoded reading missing %s", literal)
		}
	}
	if bytes.Contains(body, []byte(`"service_tier":null`)) {
		t.Fatal("absent predicate became null")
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
