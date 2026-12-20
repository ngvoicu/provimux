package cliproxy

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

// providers.dev's v2 readings catalog. Every test serves providers.dev from an in-process
// transport; none reaches the real site.

type provimuxV3Shard struct {
	status int
	etag   string
	body   []byte
}

// provimuxV3Transport serves GET https://providers.dev/api/v3/meta and /api/v3/readings/{provider}
// with conditional ETag/304 handling and optional failure or hang injection.
type provimuxV3Transport struct {
	mu       sync.Mutex
	status   int
	metaETag string
	metaBody []byte
	shards   map[string]provimuxV3Shard
	requests []*http.Request
	hang     chan struct{}
	err      error
}

func newProvimuxV3Transport() *provimuxV3Transport {
	return &provimuxV3Transport{status: http.StatusOK, shards: map[string]provimuxV3Shard{}}
}

func (pd *provimuxV3Transport) RoundTrip(r *http.Request) (*http.Response, error) {
	pd.mu.Lock()
	pd.requests = append(pd.requests, r.Clone(context.Background()))
	status, metaETag, metaBody, hang, netErr := pd.status, pd.metaETag, pd.metaBody, pd.hang, pd.err
	var shard provimuxV3Shard
	var hasShard bool
	if strings.HasPrefix(r.URL.Path, "/api/v3/readings/") {
		provider := strings.TrimPrefix(r.URL.Path, "/api/v3/readings/")
		shard, hasShard = pd.shards[provider]
	}
	pd.mu.Unlock()

	if hang != nil {
		select {
		case <-hang:
		case <-r.Context().Done():
			return nil, r.Context().Err()
		}
		return nil, context.Canceled
	}
	if netErr != nil {
		return nil, netErr
	}
	respond := func(code int, etag string, body []byte) *http.Response {
		hdr := http.Header{}
		if etag != "" {
			hdr.Set("ETag", etag)
			if code == http.StatusOK && r.Header.Get("If-None-Match") == etag {
				return &http.Response{Request: r, StatusCode: http.StatusNotModified, Header: hdr, Body: io.NopCloser(bytes.NewReader(nil))}
			}
		}
		return &http.Response{Request: r, StatusCode: code, Header: hdr, Body: io.NopCloser(bytes.NewReader(body))}
	}
	switch {
	case r.URL.Path == "/api/v3/meta":
		if status == 0 {
			status = http.StatusOK
		}
		return respond(status, metaETag, metaBody), nil
	case hasShard:
		code := shard.status
		if code == 0 {
			code = http.StatusOK
		}
		return respond(code, shard.etag, shard.body), nil
	default:
		return respond(http.StatusNotFound, "", []byte("not found")), nil
	}
}

func (pd *provimuxV3Transport) serveListings(etag string, generated time.Time, providers ...readings.ProviderReadings) {
	gen := generated.UTC().Format(time.RFC3339)
	snap := readings.Snapshot{
		ContractVersion: 3,
		DatasetVersion:  "ds-" + gen,
		GeneratedAt:     readings.Instant(gen),
	}
	names := make([]string, 0, len(providers))
	shards := make(map[string]provimuxV3Shard, len(providers))
	for _, p := range providers {
		names = append(names, p.Provider)
		body, _ := json.Marshal(readings.One[readings.ProviderReadings]{Meta: snap, Data: p})
		shardTag := ""
		if etag != "" {
			shardTag = `"` + strings.Trim(etag, `"`) + "-" + p.Provider + `"`
		}
		shards[p.Provider] = provimuxV3Shard{status: http.StatusOK, etag: shardTag, body: body}
	}
	metaBody, _ := json.Marshal(readings.Meta{
		Snapshot:  snap,
		Directory: readings.Directory{Providers: names, PIRoutes: []readings.PIWay{}},
	})
	pd.mu.Lock()
	defer pd.mu.Unlock()
	pd.status = http.StatusOK
	pd.metaETag = etag
	pd.metaBody = metaBody
	pd.shards = shards
	pd.err = nil
}

func (pd *provimuxV3Transport) serveMeta(status int, etag string, body []byte) {
	pd.mu.Lock()
	defer pd.mu.Unlock()
	pd.status = status
	pd.metaETag = etag
	pd.metaBody = body
	pd.err = nil
}

func (pd *provimuxV3Transport) serveShard(provider string, status int, etag string, body []byte) {
	pd.mu.Lock()
	defer pd.mu.Unlock()
	if pd.shards == nil {
		pd.shards = map[string]provimuxV3Shard{}
	}
	pd.shards[provider] = provimuxV3Shard{status: status, etag: etag, body: body}
}

func (pd *provimuxV3Transport) metaCount() int {
	pd.mu.Lock()
	defer pd.mu.Unlock()
	n := 0
	for _, req := range pd.requests {
		if req.URL.Path == "/api/v3/meta" {
			n++
		}
	}
	return n
}

func (pd *provimuxV3Transport) requestsSnapshot() []*http.Request {
	pd.mu.Lock()
	defer pd.mu.Unlock()
	return append([]*http.Request(nil), pd.requests...)
}

func provimuxInt64(v int64) *int64 { return &v }
func provimuxStr(v string) *string { return &v }

// provimuxTestRow is a listing provider's model as a test states it: the reading's fields the gap fill reads.
type provimuxTestRow struct {
	ID                                string
	Name                              *string
	Window, Output                    *int64
	InputModalities, OutputModalities []string
	Variants                          []string
}

// provimuxV3Provider is a listing provider's readings of the rows, listing-only like a listed model without an
// entry.
func provimuxV3Provider(provider string, rows ...provimuxTestRow) readings.ProviderReadings {
	limit := func(value *int64) *readings.Limit {
		if value == nil {
			return nil
		}
		return &readings.Limit{Value: value, Source: "listing"}
	}
	list := make([]readings.Reading, 0, len(rows))
	for _, row := range rows {
		r := provimuxTestReading(provider, row.ID, nil, nil)
		if row.Name != nil {
			r.Name = *row.Name
		}
		r.ListingOnly, r.Variants = true, row.Variants
		r.Limits = readings.Limits{InputWindow: limit(row.Window), MaxOutput: limit(row.Output)}
		r.Modalities = readings.Modalities{Input: row.InputModalities, Output: row.OutputModalities}
		list = append(list, r)
	}
	return readings.ProviderReadings{Provider: provider, Readings: list}
}

func (s *Service) setTestReadingsTransport(rt http.RoundTripper) {
	s.readingsRefresh.mu.Lock()
	s.readingsRefresh.transport = rt
	s.readingsRefresh.prepared = false
	s.readingsRefresh.mu.Unlock()
}

// provimuxV3Unstated is providers.dev's reading of Devin's provimux-test-unstated: every field
// stated, so the test shows which ones the vendor's list keeps and which ones providers.dev fills.
func provimuxV3Unstated(maxOutput int64) provimuxTestRow {
	return provimuxTestRow{
		ID:               "provimux-test-unstated",
		Name:             provimuxStr("Provimux Test Unstated (providers.dev)"),
		Window:           provimuxInt64(131072),
		Output:           provimuxInt64(maxOutput),
		InputModalities:  []string{"text", "image"},
		OutputModalities: []string{"text"},
		Variants:         []string{"provimux-test-unstated-low", "provimux-test-unstated-high"},
	}
}

// provimuxPublishedReset gives the test an empty readings view, on, and empties it again afterwards.
func provimuxPublishedReset(t *testing.T) {
	t.Helper()
	provimuxActiveReadings.set(nil, true, nil, false, time.Time{}, nil)
	registry.ProvimuxCatalogOverlayChanged()
	previousDefault := registry.SetProvimuxPublishedListsDefault(true)
	t.Cleanup(func() {
		provimuxActiveReadings.set(nil, false, nil, false, time.Time{}, nil)
		registry.ProvimuxCatalogOverlayChanged()
		registry.SetProvimuxPublishedListsDefault(previousDefault)
	})
}

func provimuxSeedReadingsCache(t *testing.T, root string, generated time.Time, providers ...readings.ProviderReadings) {
	t.Helper()
	pd := newProvimuxV3Transport()
	pd.serveListings(`"v1"`, generated, providers...)
	client, err := readings.NewClient(readings.Options{
		CacheRoot: root,
		Transport: pd,
		Now:       func() time.Time { return generated.Add(time.Minute) },
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Refresh(t.Context()); err != nil {
		t.Fatalf("seed readings cache: %v", err)
	}
}

// provimuxDevinLogin registers a Devin login whose vendor's list is provimuxDevinRecorded (provimux-test-learned
// and provimux-test-unstated are learned: the catalog lacks both; provimux-test-unstated's answer states no output limit and no levels).
func provimuxDevinLogin(t *testing.T) (*Service, *coreauth.Auth) {
	t.Helper()
	return provimuxDevinLoginAt(t, "")
}

// provimuxDevinLoginAt is provimuxDevinLogin with the service's config file at configPath, so the disk
// cache beside it is opened at the first registration, as at a real start.
func provimuxDevinLoginAt(t *testing.T, configPath string) (*Service, *coreauth.Auth) {
	t.Helper()
	previous := devinLiveModelListDo
	devinLiveModelListDo = func(_ context.Context, _ *config.Config, _ *coreauth.Auth, _ *http.Request) (*http.Response, error) {
		recorder := httptest.NewRecorder()
		_, _ = recorder.Write(provimuxDevinRecorded)
		return recorder.Result(), nil
	}
	t.Cleanup(func() { devinLiveModelListDo = previous })
	executor := &liveListExecutor{provider: "devin"}
	cfg := provimuxOn()
	cfg.Models.PublishedLists = new(true)
	svc, auth := provimuxService(t, cfg, executor, &coreauth.Auth{ID: "devin-published-test", Provider: "devin",
		Attributes: map[string]string{"auth_kind": "oauth"}, Metadata: map[string]any{"api_key": "devin-session", "email": "office@providers.dev"}})
	svc.configPath = configPath
	svc.registerModelsForAuth(t.Context(), auth)
	provimuxRefresh(svc, executor, false)
	return svc, auth
}

func provimuxRegisteredModel(auth *coreauth.Auth, id string) *ModelInfo {
	for _, model := range registry.GetGlobalRegistry().GetModelsForClient(auth.ID) {
		if model.ID == id {
			return model
		}
	}
	return nil
}

func provimuxStatusRow(t *testing.T, auth *coreauth.Auth, id string) (row struct {
	Context, Output int
	Levels          []string
	Name            string
	Sources         map[string]string
}) {
	t.Helper()
	state, _ := provimuxLiveListSource{}.ModelListLogin(auth, true, true, false)
	for _, model := range state.Models {
		if model.ID == id {
			row.Context, row.Output, row.Levels, row.Name, row.Sources = model.Context, model.Output, model.Levels, model.Name, model.Sources
			return row
		}
	}
	t.Fatalf("no status row %s", id)
	return row
}

// A learned model gets its limits from providers.dev: every field the vendor's list does not state, and
// only those, and never the thinking block (provimux-test-unstated keeps the output limit from providers.dev and gets no
// levels from it). A model the catalog has keeps every value the catalog states: providers.dev only fills
// gaps.
func TestProvimuxPublishedFillsALearnedModel(t *testing.T) {
	provimuxLiveReset(t)
	provimuxPublishedReset(t)
	pd := newProvimuxV3Transport()
	svc, auth := provimuxDevinLogin(t)
	svc.setTestReadingsTransport(pd)

	before := provimuxRegisteredModel(auth, "devin/provimux-test-unstated")
	if before == nil || before.MaxCompletionTokens != 0 || before.Thinking != nil || before.ContextLength != 262144 {
		t.Fatalf("before: %+v", before)
	}
	beforeRow := provimuxStatusRow(t, auth, "devin/provimux-test-unstated")
	t.Logf("before: context=%d (%s) output=%d (%s) levels=%v (%s) name=%q (%s)", beforeRow.Context, beforeRow.Sources["context"],
		beforeRow.Output, beforeRow.Sources["output"], beforeRow.Levels, beforeRow.Sources["reasoning_levels"], beforeRow.Name, beforeRow.Sources["display_name"])
	if beforeRow.Sources["output"] != "" || beforeRow.Sources["reasoning_levels"] != "" {
		t.Fatalf("before: no source states the output limit or levels: %v", beforeRow.Sources)
	}
	catalogSWE := registry.LookupDevinModel("swe-2")
	if catalogSWE == nil {
		t.Fatal("swe-2 must be in the catalog")
	}

	generated := liveModelListNow().UTC().Truncate(time.Second)
	pd.serveListings(`"v1"`, generated, provimuxV3Provider("devin",
		provimuxV3Unstated(32768),
		provimuxTestRow{
			ID: "provimux-test-learned", Name: provimuxStr("other"),
			Window: provimuxInt64(1), Output: provimuxInt64(2),
			InputModalities: []string{"audio"}, OutputModalities: []string{"image"},
		},
		provimuxTestRow{
			ID: "swe-2", Output: provimuxInt64(int64(catalogSWE.MaxCompletionTokens + 1000)),
		},
	))
	svc.refreshProvimuxReadingsNow(t.Context(), svc.cfg)

	after := provimuxRegisteredModel(auth, "devin/provimux-test-unstated")
	afterRow := provimuxStatusRow(t, auth, "devin/provimux-test-unstated")
	t.Logf("after:  context=%d (%s) output=%d (%s) levels=%v (%s) name=%q (%s)", afterRow.Context, afterRow.Sources["context"],
		afterRow.Output, afterRow.Sources["output"], afterRow.Levels, afterRow.Sources["reasoning_levels"], afterRow.Name, afterRow.Sources["display_name"])
	if after == nil || after.MaxCompletionTokens != 32768 || after.ContextLength != 262144 || after.DisplayName != "Provimux Test Unstated" ||
		after.Thinking != nil ||
		strings.Join(after.SupportedInputModalities, ",") != "text" {
		t.Fatalf("after: %+v thinking=%+v", after, after.Thinking)
	}
	if afterRow.Sources["output"] != "published" || afterRow.Sources["reasoning_levels"] != "" || len(afterRow.Levels) != 0 ||
		afterRow.Sources["context"] != "live" || afterRow.Sources["display_name"] != "live" || afterRow.Sources["input_modalities"] != "live" {
		t.Fatalf("after: sources %v", afterRow.Sources)
	}
	// The executor's lookup sees the same values.
	if model := registry.LookupDevinModel("provimux-test-unstated-high"); model == nil || model.MaxCompletionTokens != 32768 {
		t.Fatalf("lookup: %+v", model)
	}
	// A learned model whose vendor's list states every field keeps the vendor's values.
	neon := provimuxRegisteredModel(auth, "devin/provimux-test-learned")
	if neon == nil || neon.ContextLength != 1048576 || neon.MaxCompletionTokens != 65536 || neon.DisplayName != "Provimux Test Learned" ||
		strings.Join(neon.Thinking.Levels, ",") != "low,medium,high" || strings.Join(neon.SupportedInputModalities, ",") != "text,image" {
		t.Fatalf("neon: %+v", neon)
	}
	// A model the catalog has: the catalog states its output limit, so providers.dev's differing one is
	// not taken, in the registration, the status endpoint or the executors' lookups.
	swe := provimuxRegisteredModel(auth, "devin/swe-2")
	t.Logf("catalog model devin/swe-2: catalog output=%d, providers.dev output=%d, registered output=%d",
		catalogSWE.MaxCompletionTokens, catalogSWE.MaxCompletionTokens+1000, swe.MaxCompletionTokens)
	if swe == nil || swe.MaxCompletionTokens != catalogSWE.MaxCompletionTokens || swe.ContextLength != catalogSWE.ContextLength {
		t.Fatalf("catalog model: %+v, catalog %+v", swe, catalogSWE)
	}
	if row := provimuxStatusRow(t, auth, "devin/swe-2"); row.Sources["output"] != "built-in" || row.Output != catalogSWE.MaxCompletionTokens {
		t.Fatalf("a catalog model's sources: %v", row.Sources)
	}
	if model := registry.LookupDevinModel("swe-2"); model == nil || model.MaxCompletionTokens != catalogSWE.MaxCompletionTokens {
		t.Fatalf("the executor's lookup: %+v", model)
	}

	// Option off: the vendor's and the catalog's values alone again.
	svc.cfg.Models.PublishedLists = new(false)
	provimuxSetPublishedOn(false)
	svc.provimuxPublishedChanged([]string{"devin"})
	if off := provimuxRegisteredModel(auth, "devin/provimux-test-unstated"); off == nil || off.MaxCompletionTokens != 0 || off.Thinking != nil {
		t.Fatalf("option off: %+v", off)
	}
	if off := provimuxRegisteredModel(auth, "devin/swe-2"); off == nil || off.MaxCompletionTokens != catalogSWE.MaxCompletionTokens {
		t.Fatalf("option off, catalog model: %+v", off)
	}
}

// The request: fixed v2 meta and provider shard paths, no query string, no header beyond
// User-Agent and If-None-Match (Go's transport adds Accept-Encoding). A 304 keeps the dispatch
// catalog pointer and reported fetched_at unchanged.
func TestProvimuxPublished304ChangesNothing(t *testing.T) {
	provimuxLiveReset(t)
	provimuxPublishedReset(t)
	dir := t.TempDir()
	t.Setenv("WRITABLE_PATH", "")
	pd := newProvimuxV3Transport()
	svc, auth := provimuxDevinLoginAt(t, filepath.Join(dir, "config.yaml"))
	svc.setTestReadingsTransport(pd)
	// date-safe: the store's clock is set to it.
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	liveModelListNow = func() time.Time { return now }
	generated := now.Add(-time.Hour)

	pd.serveListings(`"v1"`, generated, provimuxV3Provider("devin", provimuxV3Unstated(32768)))
	svc.refreshProvimuxReadingsNow(t.Context(), svc.cfg)
	file := filepath.Join(dir, "readings", "current.json")
	if _, err := os.ReadFile(file); err != nil {
		t.Fatal(err)
	}
	heldBefore, statusBefore := svc.ProvimuxReadings()
	stateBefore := provimuxReadingsStateOf()
	wantVersion := "ds-" + generated.Format(time.RFC3339)
	if stateBefore.State != "held" || stateBefore.DatasetVersion != wantVersion || stateBefore.Failure != nil || stateBefore.FromCache {
		t.Fatalf("state = %+v", stateBefore)
	}
	// The next fetch is due in 6 hours, not before.
	if !statusBefore.Next.Equal(now.Add(6 * time.Hour)) {
		t.Fatalf("next = %v, want %v", statusBefore.Next, now.Add(6*time.Hour))
	}

	now = now.Add(6 * time.Hour)
	svc.refreshProvimuxReadingsNow(t.Context(), svc.cfg)
	if pd.metaCount() != 2 {
		t.Fatalf("meta requests = %d", pd.metaCount())
	}
	reqs := pd.requestsSnapshot()
	for i, req := range reqs {
		if req.URL.Scheme != "https" || req.URL.Host != "providers.dev" || req.URL.RawQuery != "" {
			t.Fatalf("request %d URL = %s", i, req.URL)
		}
		for name := range req.Header {
			if name != "Accept" && name != "User-Agent" && name != "If-None-Match" && name != "Accept-Encoding" {
				t.Fatalf("request %d sends header %s", i, name)
			}
		}
		if !strings.HasPrefix(req.Header.Get("User-Agent"), "provimux/") {
			t.Fatalf("user agent = %q", req.Header.Get("User-Agent"))
		}
	}
	var metaReqs []*http.Request
	for _, req := range reqs {
		if req.URL.Path == "/api/v3/meta" {
			metaReqs = append(metaReqs, req)
		}
	}
	if len(metaReqs) != 2 || metaReqs[0].Header.Get("If-None-Match") != "" || metaReqs[1].Header.Get("If-None-Match") != `"v1"` {
		t.Fatal("the second meta request is conditional on the held ETag")
	}
	heldAfter, statusAfter := svc.ProvimuxReadings()
	if heldAfter != heldBefore {
		t.Fatal("304 replaced the held catalog pointer")
	}
	stateAfter := provimuxReadingsStateOf()
	if stateAfter != stateBefore {
		t.Fatalf("304 changed the state: %+v -> %+v", stateBefore, stateAfter)
	}
	if model := provimuxRegisteredModel(auth, "devin/provimux-test-unstated"); model == nil || model.MaxCompletionTokens != 32768 {
		t.Fatalf("304 changed the model: %+v", model)
	}
	if !statusAfter.Next.Equal(now.Add(6 * time.Hour)) {
		t.Fatalf("304 next = %v, want %v", statusAfter.Next, now.Add(6*time.Hour))
	}
}

// A malformed provider shard rejects the whole candidate atomically and keeps the previous complete
// catalog intact.
func TestProvimuxPublishedMalformedShardKeepsHeldCatalog(t *testing.T) {
	provimuxLiveReset(t)
	provimuxPublishedReset(t)
	pd := newProvimuxV3Transport()
	svc, auth := provimuxDevinLogin(t)
	svc.setTestReadingsTransport(pd)
	generated := liveModelListNow().UTC().Truncate(time.Second)

	pd.serveListings(`"v1"`, generated,
		provimuxV3Provider("devin", provimuxV3Unstated(32768)),
		provimuxV3Provider("openai-codex", provimuxTestRow{ID: "gpt-9", Output: provimuxInt64(1000)}),
	)
	svc.refreshProvimuxReadingsNow(t.Context(), svc.cfg)

	for name, body := range map[string][]byte{
		"truncated": []byte(`{"meta":{"contract_version":3`),
		"wrong_id":  []byte(`{"meta":{"contract_version":3,"dataset_version":"ds-bad","generated_at":"` + generated.Add(time.Minute).Format(time.RFC3339) + `"},"data":{"provider":"wrong","readings":[]}}`),
	} {
		pd.serveListings(`"v-`+name+`"`, generated.Add(time.Minute),
			provimuxV3Provider("devin", provimuxV3Unstated(1)),
			provimuxV3Provider("openai-codex", provimuxTestRow{ID: "gpt-9", Output: provimuxInt64(2000)}),
		)
		pd.serveShard("devin", http.StatusOK, `"v-`+name+`-bad"`, body)
		svc.refreshProvimuxReadingsNow(t.Context(), svc.cfg)
		if model := provimuxRegisteredModel(auth, "devin/provimux-test-unstated"); model == nil || model.MaxCompletionTokens != 32768 {
			t.Fatalf("%s devin shard: the held catalog stays: %+v", name, model)
		}
		if row, ok := provimuxActiveReadings.lookupGapRow("codex", "gpt-9"); !ok || row.Output != 1000 {
			t.Fatalf("%s devin shard: codex keeps the held snapshot atomically: %+v", name, row)
		}
		if state := provimuxReadingsStateOf(); state.State != "held" || state.Failure == nil || state.Failure.Category != readings.FailureResponse {
			t.Fatalf("%s: expected held + invalid_response failure, got %+v", name, state)
		}
	}
}

// 500, a cut-off body, an invalid meta version and an older snapshot: the held catalog stays, the
// failure is a code, and the retry follows 10 minutes, 1 hour, then 6 hours.
func TestProvimuxPublishedFailuresKeepTheHeldDocument(t *testing.T) {
	provimuxLiveReset(t)
	provimuxPublishedReset(t)
	pd := newProvimuxV3Transport()
	svc, auth := provimuxDevinLogin(t)
	svc.setTestReadingsTransport(pd)
	// date-safe: the store's clock is set to it.
	now := time.Date(2026, 11, 24, 12, 0, 0, 0, time.UTC)
	liveModelListNow = func() time.Time { return now }
	generated := now.Add(-24 * time.Hour)
	pd.serveListings(`"v1"`, generated, provimuxV3Provider("devin", provimuxV3Unstated(32768)))
	svc.refreshProvimuxReadingsNow(t.Context(), svc.cfg)
	wantVersion := "ds-" + generated.Format(time.RFC3339)

	olderMeta, _ := json.Marshal(readings.Meta{
		Snapshot:  readings.Snapshot{ContractVersion: 3, DatasetVersion: "ds-older", GeneratedAt: readings.Instant(generated.Add(-24 * time.Hour).Format(time.RFC3339))},
		Directory: readings.Directory{Providers: []string{"devin"}, PIRoutes: []readings.PIWay{}},
	})
	badVersionMeta, _ := json.Marshal(readings.Meta{
		Snapshot:  readings.Snapshot{ContractVersion: 99, DatasetVersion: "ds-v99", GeneratedAt: readings.Instant(now.Format(time.RFC3339))},
		Directory: readings.Directory{Providers: []string{"devin"}, PIRoutes: []readings.PIWay{}},
	})

	cases := []struct {
		name     string
		status   int
		body     []byte
		category string
		code     int
		wait     time.Duration
	}{
		{"500", http.StatusInternalServerError, []byte("internal"), readings.FailureHTTP, 500, 10 * time.Minute},
		{"cut-off", http.StatusOK, []byte(`{"contract_version":3,"dataset_version":"x"`), readings.FailureResponse, 0, time.Hour},
		{"bad-version", http.StatusOK, badVersionMeta, readings.FailureResponse, 0, 6 * time.Hour},
		{"older", http.StatusOK, olderMeta, readings.FailureResponse, 0, 6 * time.Hour},
	}
	for _, tc := range cases {
		pd.serveMeta(tc.status, `"v-`+tc.name+`"`, tc.body)
		svc.refreshProvimuxReadingsNow(t.Context(), svc.cfg)
		state := provimuxReadingsStateOf()
		if state.State != "held" || state.DatasetVersion != wantVersion || state.Failure == nil ||
			state.Failure.Category != tc.category || state.Failure.HTTPStatus != tc.code {
			t.Fatalf("%s: state %+v failure %+v", tc.name, state, state.Failure)
		}
		_, status := svc.ProvimuxReadings()
		if !status.Next.Equal(now.Add(tc.wait)) {
			t.Fatalf("%s: retry at %v, want %v", tc.name, status.Next, now.Add(tc.wait))
		}
		if model := provimuxRegisteredModel(auth, "devin/provimux-test-unstated"); model == nil || model.MaxCompletionTokens != 32768 {
			t.Fatalf("%s: the model changed: %+v", tc.name, model)
		}
	}
	// A success clears the failure and the backoff.
	pd.serveListings(`"v2"`, now, provimuxV3Provider("devin", provimuxV3Unstated(40000)))
	svc.refreshProvimuxReadingsNow(t.Context(), svc.cfg)
	if state := provimuxReadingsStateOf(); state.Failure != nil || svc.readingsRefresh.failures != 0 {
		t.Fatalf("after success: %+v (failures=%d)", state, svc.readingsRefresh.failures)
	}
	if model := provimuxRegisteredModel(auth, "devin/provimux-test-unstated"); model == nil || model.MaxCompletionTokens != 40000 {
		t.Fatalf("after success: %+v", model)
	}
}

// providers.dev unreachable at start: the start never waits for it, no list is emptied, and the disk copy
// of the last run fills the learned model before any request.
func TestProvimuxPublishedUnreachableAtStart(t *testing.T) {
	provimuxLiveReset(t)
	provimuxPublishedReset(t)
	dir := t.TempDir()
	t.Setenv("WRITABLE_PATH", "")
	generated := liveModelListNow().UTC().Add(-time.Hour).Truncate(time.Second)
	provimuxSeedReadingsCache(t, dir, generated, provimuxV3Provider("devin", provimuxV3Unstated(32768)))

	// providers.dev hangs: it accepts the request and never answers.
	pd := newProvimuxV3Transport()
	release := make(chan struct{})
	pd.hang = release
	t.Cleanup(func() { close(release) })

	// The start: the disk copy is read at the first registration, before any request; the live list
	// arrives; then the background fetcher starts, and providers.dev never answers.
	started := time.Now()
	svc, auth := provimuxDevinLoginAt(t, filepath.Join(dir, "config.yaml"))
	if elapsed := time.Since(started); elapsed > 250*time.Millisecond {
		t.Fatalf("registration waited: %s", elapsed)
	}
	if model := provimuxRegisteredModel(auth, "devin/provimux-test-unstated"); model == nil || model.MaxCompletionTokens != 32768 {
		t.Fatalf("the disk copy fills the learned model before any answer: %+v", model)
	}
	if state := provimuxReadingsStateOf(); state.State != "held" || !state.FromCache {
		t.Fatalf("state from the cache: %+v", state)
	}

	svc.setTestReadingsTransport(pd)
	svc.readingsRefresh.assetTimeout = 300 * time.Millisecond
	// Re-arm client with the hanging transport and short timeout before background start.
	svc.readingsRefresh.mu.Lock()
	svc.readingsRefresh.prepared = false
	svc.readingsRefresh.mu.Unlock()

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	t.Cleanup(svc.stopProvimuxReadings)
	svc.startProvimuxReadings(ctx, svc.cfg)
	svc.registerModelsForAuth(t.Context(), auth)
	if elapsed := time.Since(started); elapsed > 250*time.Millisecond {
		t.Fatalf("registration waited for providers.dev: %s", elapsed)
	}
	// The hanging fetch times out: a network failure; nothing is emptied.
	deadline := time.Now().Add(5 * time.Second)
	for provimuxReadingsStateOf().Failure == nil && time.Now().Before(deadline) {
		time.Sleep(20 * time.Millisecond)
	}
	if state := provimuxReadingsStateOf(); state.Failure == nil || state.Failure.Category != readings.FailureNetwork || state.State != "held" {
		t.Fatalf("after the timeout: %+v", state)
	}
	if ids := provimuxRegistered(auth); len(ids) != 4 {
		t.Fatalf("the login's list was emptied: %v", ids)
	}
	cancel()
}

// Unreachable with nothing on disk: the vendor's values alone, state none, and the start goes on.
func TestProvimuxPublishedUnreachableWithoutCache(t *testing.T) {
	provimuxLiveReset(t)
	provimuxPublishedReset(t)
	pd := newProvimuxV3Transport()
	pd.err = errors.New("connection refused")
	svc, auth := provimuxDevinLogin(t)
	svc.setTestReadingsTransport(pd)
	svc.refreshProvimuxReadingsNow(t.Context(), svc.cfg)
	state := provimuxReadingsStateOf()
	if state.State != "none" || state.Failure == nil || state.Failure.Category != readings.FailureNetwork {
		t.Fatalf("state = %+v", state)
	}
	if ids := provimuxRegistered(auth); len(ids) != 4 {
		t.Fatalf("registered = %v", ids)
	}
	if model := provimuxRegisteredModel(auth, "devin/provimux-test-unstated"); model == nil || model.MaxCompletionTokens != 0 || model.ContextLength != 262144 {
		t.Fatalf("provimux-test-unstated = %+v", model)
	}
}

// POST /v8/management/models/refresh reaches the readings fetcher through the registry's hook.
func TestProvimuxPublishedRefreshHook(t *testing.T) {
	provimuxLiveReset(t)
	provimuxPublishedReset(t)
	pd := newProvimuxV3Transport()
	generated := liveModelListNow().UTC().Truncate(time.Second)
	pd.serveListings(`"v1"`, generated, provimuxV3Provider("devin", provimuxV3Unstated(32768)))
	cfg := provimuxOn()
	cfg.Models.PublishedLists = new(true)
	svc := &Service{cfg: cfg, coreManager: coreauth.NewManager(nil, nil, nil)}
	svc.setTestReadingsTransport(pd)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	t.Cleanup(svc.stopProvimuxReadings)
	svc.startProvimuxReadings(ctx, cfg)
	waitReadings(t, svc, func(c *readings.Catalog, st ProvimuxReadingsStatus) bool {
		return c != nil && pd.metaCount() >= 1 && !st.Refreshing
	})
	registry.RequestProvimuxReadingsRefresh()
	waitReadings(t, svc, func(_ *readings.Catalog, st ProvimuxReadingsStatus) bool {
		return pd.metaCount() >= 2 && !st.Refreshing
	})
	if pd.metaCount() != 2 {
		t.Fatalf("meta requests = %d", pd.metaCount())
	}
}

// Per field: the vendor's list where the catalog leaves the field empty (as built), else the catalog, else
// providers.dev filling a gap both leave. The thinking block is never the vendor's.
func TestProvimuxVendorBeforePublishedOnlyWhereTheCatalogIsEmpty(t *testing.T) {
	raw := &ModelInfo{ID: "m", DisplayName: "Catalog", MaxCompletionTokens: 8000}
	filled := &ModelInfo{ID: "m", DisplayName: "Catalog", MaxCompletionTokens: 8000, ContextLength: 200000,
		SupportedInputModalities: []string{"text", "image"}}
	vendor := &ModelInfo{ID: "m", DisplayName: "Vendor", MaxCompletionTokens: 4000, ContextLength: 131072,
		Thinking: &registry.ThinkingSupport{Levels: []string{"medium"}}}
	merged := fillLiveModelOver(raw, filled, vendor)
	if merged.MaxCompletionTokens != 8000 || merged.ContextLength != 131072 || merged.DisplayName != "Catalog" || merged.Thinking != nil ||
		strings.Join(merged.SupportedInputModalities, ",") != "text,image" {
		t.Fatalf("merged = %+v thinking %+v", merged, merged.Thinking)
	}
	sources := map[string]string{}
	provimuxFieldSources(sources, vendor, raw, false, filled)
	if sources["output"] != "built-in" || sources["context"] != "live" || sources["display_name"] != "built-in" ||
		sources["input_modalities"] != "published" || sources["reasoning_levels"] != "" {
		t.Fatalf("sources = %v", sources)
	}
}

// A login without a live list (live lists off): the catalog decides which models it offers and every value
// it states; a listing that differs changes neither.
func TestProvimuxPublishedLeavesTheCatalogWithoutALiveList(t *testing.T) {
	provimuxLiveReset(t)
	provimuxPublishedReset(t)
	pd := newProvimuxV3Transport()
	catalogSWE := registry.LookupDevinModel("swe-2")
	cfg := &config.Config{}
	cfg.Models.LiveLists = new(false)
	cfg.Models.PublishedLists = new(true)
	executor := &liveListExecutor{provider: "devin"}
	svc, auth := provimuxService(t, cfg, executor, &coreauth.Auth{ID: "devin-no-list", Provider: "devin",
		Attributes: map[string]string{"auth_kind": "oauth"}, Metadata: map[string]any{"api_key": "devin-session", "email": "office@providers.dev"}})
	svc.setTestReadingsTransport(pd)
	svc.registerModelsForAuth(t.Context(), auth)
	before := provimuxRegistered(auth)
	generated := liveModelListNow().UTC().Truncate(time.Second)
	pd.serveListings(`"v1"`, generated, provimuxV3Provider("devin",
		provimuxTestRow{ID: "swe-2", Output: provimuxInt64(int64(catalogSWE.MaxCompletionTokens / 2))},
		provimuxV3Unstated(32768),
	))
	svc.refreshProvimuxReadingsNow(t.Context(), svc.cfg)
	if after := provimuxRegistered(auth); strings.Join(after, ",") != strings.Join(before, ",") {
		t.Fatalf("the listing decided which models the login offers: %v -> %v", before, after)
	}
	if swe := provimuxRegisteredModel(auth, "devin/swe-2"); swe == nil || swe.MaxCompletionTokens != catalogSWE.MaxCompletionTokens {
		t.Fatalf("swe-2 = %+v", swe)
	}
}

func TestProvimuxPublishedUltraChanges(t *testing.T) {
	h, _, pd := ultraDiscovery(t)
	s := h.service
	a := ultraLogin(t, h, "ultra-refresh.json", nil, nil)
	b := ultraLogin(t, h, "ultra-excluded.json", map[string]string{"excluded_models": "gemini-extra"}, nil)
	if provimuxRegisteredModel(a, "gemini-flash-lite-latest") == nil {
		t.Fatal("missing cold fallback")
	}
	now := time.Now().Add(-time.Hour)
	publish := func(plan ...readings.ProviderReadings) {
		t.Helper()
		now = now.Add(time.Minute)
		pd.serveListings("", now, plan...)
		s.refreshProvimuxReadingsNow(t.Context(), s.cfg)
		if _, st := s.ProvimuxReadings(); st.Err != nil {
			t.Fatal(st.Err)
		}
	}
	const id = "gemini-helium"
	publish(ultraPlan(id))
	ultraRegistered(t, a, id)
	publish(ultraPlan(id, "gemini-extra"))
	ultraRegistered(t, a, id, "gemini-extra")
	ultraRegistered(t, b, id)
	publish(ultraPlan("gemini-extra", id))
	ultraRegistered(t, a, "gemini-extra", id)
	plan := ultraPlan(id)
	publish(plan)
	ultraRegistered(t, a, id)
	plan.Readings[0].EffortLevels = []string{"high"}
	publish(plan)
	if m := ultraRegistered(t, a, id)[0]; m.Thinking == nil || strings.Join(m.Thinking.Levels, ",") != "high" {
		t.Fatalf("stale efforts %+v", m.Thinking)
	}
	plan.Readings[0].Limits.MaxOutput.Value = new(int64(1024))
	publish(plan)
	if m := ultraRegistered(t, a, id)[0]; m.MaxCompletionTokens != 1024 {
		t.Fatal("stale limit")
	}
	plan.Readings[0].Modalities.Input = []string{"text"}
	publish(plan)
	if m := ultraRegistered(t, a, id)[0]; len(m.SupportedInputModalities) != 1 {
		t.Fatal("stale input kinds")
	}
	plan.Readings[0].APIs = []string{"messages"}
	publish(plan)
	ultraRegistered(t, a)
	publish(ultraPlan(id))
	plan = ultraPlan(id)
	plan.Readings[0].Access = new("api")
	publish(plan)
	ultraRegistered(t, a)
	publish(ultraPlan(id))
	plan = ultraPlan(id)
	plan.Readings[0].ListingOnly = true
	publish(plan)
	ultraRegistered(t, a)
	publish(ultraPlan(id))
	publish(ultraPlan())
	ultraRegistered(t, a)
	publish(ultraPlan(id))
	publish()
	ultraRegistered(t, a)
	ultraRegistered(t, b)
}

func TestProvimuxPublishedUltraPersistenceError(t *testing.T) {
	h, _, pd := ultraDiscovery(t, ultraPlan("gemini-helium"))
	s := h.service
	auth := ultraLogin(t, h, "ultra-persistence.json", nil, nil)
	ultraRegistered(t, auth, "gemini-helium")
	// A directory at the target rejects atomic replacement even when run as root.
	file := filepath.Join(os.Getenv("WRITABLE_PATH"), "readings", "current.json")
	if err := os.Rename(file, file+".saved"); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(file, 0700); err != nil {
		t.Fatal(err)
	}
	pd.serveListings(`"v2"`, time.Now(), ultraPlan("gemini-next"))
	s.refreshProvimuxReadingsNow(t.Context(), s.cfg)
	held, st := s.ProvimuxReadings()
	if st.Err == nil || !strings.Contains(st.Err.Error(), "persist readings") || st.Failure == nil || held != provimuxActiveReadings.heldCatalog() {
		t.Fatalf("persistence failure: %+v", st)
	}
	ultraRegistered(t, auth, "gemini-next")
	if err := os.Remove(file); err != nil {
		t.Fatal(err)
	}
	s.refreshProvimuxReadingsNow(t.Context(), s.cfg)
	if cur, st := s.ProvimuxReadings(); st.Err != nil || cur != held {
		t.Fatalf("retry: %+v", st)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatal(err)
	}
}
