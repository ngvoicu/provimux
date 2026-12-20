package cliproxy

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

type readingsTestTransport func(*http.Request) (*http.Response, error)

func (f readingsTestTransport) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

func TestProvimuxReadingsLifecycle(t *testing.T) {
	// No network. A held empty directory is a complete validated publication.
	root := t.TempDir()
	t.Setenv("WRITABLE_PATH", root)
	cfg := &config.Config{}
	enabled := true
	cfg.Models.PublishedLists = &enabled
	off := *cfg
	disabled := false
	off.Models.PublishedLists = &disabled
	var mode atomic.Int64
	var count atomic.Int64
	started := make(chan struct{})
	unblock := make(chan struct{})
	finished := make(chan struct{})
	clock := time.Now().UTC().Truncate(time.Second)
	meta := readings.Meta{Snapshot: readings.Snapshot{ContractVersion: 3, DatasetVersion: "fixture",
		GeneratedAt: readings.Instant(clock.Format(time.RFC3339))}, Directory: readings.Directory{Providers: []string{}, PIRoutes: []readings.PIWay{}}}
	raw, err := json.Marshal(meta)
	if err != nil {
		t.Fatal(err)
	}
	s := &Service{}
	s.readingsRefresh.transport = readingsTestTransport(func(req *http.Request) (*http.Response, error) {
		count.Add(1)
		if req.URL.String() != "https://providers.dev/api/v3/meta" || req.Header.Get("Authorization") != "" || req.Header.Get("Cookie") != "" {
			return nil, fmt.Errorf("unexpected refresh request")
		}
		status := 200
		switch mode.Load() {
		case 1:
			if req.Header.Get("If-None-Match") != `"fixture"` {
				return nil, fmt.Errorf("missing conditional validator")
			}
			status = 304
		case 2:
			close(started)
			<-unblock
			defer close(finished)
			if req.Context().Err() == nil {
				return nil, fmt.Errorf("round was not cancelled")
			}
		case 3:
			status = 503
		}
		return &http.Response{StatusCode: status, Header: http.Header{"Etag": {`"fixture"`}}, Body: io.NopCloser(bytes.NewReader(raw))}, nil
	})
	// Keep the scheduler under test, using direct rounds only where no worker
	// can be active. Wait for worker milestones through its status.
	ctx, stop := context.WithCancel(t.Context())
	t.Cleanup(stop)
	t.Cleanup(s.stopProvimuxReadings)
	s.startProvimuxReadings(ctx, cfg)
	held := waitReadings(t, s, func(c *readings.Catalog, st ProvimuxReadingsStatus) bool {
		return c != nil && !st.Refreshing
	})
	if held.Snapshot() != meta.Snapshot || count.Load() != 1 {
		t.Fatalf("startup snapshot or requests: %+v, %d", held.Snapshot(), count.Load())
	}
	if asset, ok := held.RawMeta(); !ok || !bytes.Equal(asset.Body, raw) || asset.ETag == nil || *asset.ETag != `"fixture"` {
		t.Fatal("the held snapshot lacks the raw /meta the mirror serves")
	}
	mode.Store(1)
	s.requestProvimuxReadings()
	after := waitReadings(t, s, func(_ *readings.Catalog, st ProvimuxReadingsStatus) bool {
		return count.Load() == 2 && !st.Refreshing
	})
	if held != after {
		t.Fatal("304 changed the dispatch snapshot pointer")
	}

	mode.Store(2)
	s.requestProvimuxReadings()
	select {
	case <-started:
	case <-time.After(4 * time.Second):
		t.Fatal("refresh did not enter transport")
	}
	var readers sync.WaitGroup
	for range 50 {
		readers.Go(func() {
			if before, _ := s.ProvimuxReadings(); before != held {
				t.Error("active round detached the held snapshot")
			}
		})
	}
	readers.Wait()
	s.configureProvimuxReadings(&off)
	if c, status := s.ProvimuxReadings(); c != nil || status.Enabled {
		t.Fatal("disable did not detach the held snapshot")
	}
	close(unblock)
	<-finished
	if c, _ := s.ProvimuxReadings(); c != nil {
		t.Fatal("old round installed a snapshot after disable")
	}
	cache, err := os.ReadFile(filepath.Join(root, "readings", "current.json"))
	if err != nil || len(cache) == 0 {
		t.Fatalf("no durable snapshot: %v", err)
	}

	mode.Store(3)
	s.configureProvimuxReadings(cfg)
	if c, _ := s.ProvimuxReadings(); c == nil || c.Snapshot() != held.Snapshot() {
		t.Fatal("re-enable did not load the durable snapshot before the offline refresh")
	}
	retained := waitReadings(t, s, func(c *readings.Catalog, st ProvimuxReadingsStatus) bool {
		return c != nil && count.Load() == 4 && !st.Refreshing && st.Err != nil
	})
	if asset, ok := retained.RawMeta(); !ok || !bytes.Equal(asset.Body, raw) {
		t.Fatal("a failed refresh lost the raw snapshot the mirror serves")
	}
	for i, wait := range []time.Duration{10 * time.Minute, time.Hour, 6 * time.Hour} {
		if i != 0 {
			s.requestProvimuxReadings()
			want := int64(4 + i)
			waitReadings(t, s, func(_ *readings.Catalog, st ProvimuxReadingsStatus) bool {
				return count.Load() == want && !st.Refreshing
			})
		}
		_, status := s.ProvimuxReadings()
		if delay := time.Until(status.Next); delay > wait || delay < wait-4*time.Second {
			t.Fatalf("failed refresh %d delay %s, expected %s", i+1, delay, wait)
		}
	}
	s.stopProvimuxReadings()
	if c, status := s.ProvimuxReadings(); c != nil || status.Enabled {
		t.Fatal("shutdown left a held catalog")
	}
}

func waitReadings(t *testing.T, s *Service, ready func(*readings.Catalog, ProvimuxReadingsStatus) bool) *readings.Catalog {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 4*time.Second)
	defer cancel()
	for {
		catalog, status := s.ProvimuxReadings()
		if ready(catalog, status) {
			return catalog
		}
		select {
		case <-ctx.Done():
			t.Fatalf("refresh state: %+v", status)
		default:
			runtime.Gosched()
		}
	}
}

func TestProvimuxReadingsProviderSelection(t *testing.T) {
	h, _, pd := ultraDiscovery(t)
	names := modellists.ListingProviders()
	if len(names) != 21 || !slices.Contains(names, "google-ai-ultra") {
		t.Fatalf("selection: %v", names)
	}
	var plans []readings.ProviderReadings
	for _, id := range append(names, "unused") {
		plans = append(plans, provimuxV3Provider(id))
	}
	pd.serveListings("", time.Now(), plans...)
	client, err := readings.NewClient(readings.Options{Transport: pd})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Refresh(t.Context()); err != nil {
		t.Fatal(err)
	}
	h.service.refreshProvimuxReadingsNow(t.Context(), h.service.cfg)
	held, st := h.service.ProvimuxReadings()
	if st.Err != nil {
		t.Fatal(st.Err)
	}
	for _, catalog := range []*readings.Catalog{client.Held(), held} {
		for _, id := range names {
			if _, ok := catalog.Readings(id); !ok {
				t.Fatalf("missing %s", id)
			}
		}
		if _, ok := catalog.Readings("unused"); ok {
			t.Fatal("unselected provider fetched")
		}
	}
}

func TestProvimuxReadingsUltraSwitch(t *testing.T) {
	h, _, _ := ultraDiscovery(t, ultraPlan("gemini-helium"))
	s := h.service
	auth := ultraLogin(t, h, "ultra-switch.json", nil, nil)
	ultraRegistered(t, auth, "gemini-helium")
	// Drive the configuration transitions synchronously without a background worker.
	s.readingsRefresh.ctx = t.Context()
	on := s.currentConfig()
	off := *on
	off.Models.PublishedLists = new(false)
	s.commitConfigUpdate(&off)
	s.configureProvimuxReadings(&off)
	// A paused registration from before disable must not install its old client.
	s.prepareProvimuxReadings(on)
	if held, st := s.ProvimuxReadings(); held != nil || st.Enabled || provimuxActiveReadings.heldCatalog() != nil {
		t.Fatal("stale registration re-enabled readings")
	}
	if provimuxRegisteredModel(auth, "gemini-helium") != nil || provimuxRegisteredModel(auth, "gemini-flash-lite-latest") == nil {
		t.Fatal("published list survived disable")
	}
	s.commitConfigUpdate(on)
	s.configureProvimuxReadings(on)
	ultraRegistered(t, auth, "gemini-helium")
}

func TestProvimuxReadingsUltraConcurrentReplacement(t *testing.T) {
	for _, change := range []string{"exclusions", "disable", "remove"} {
		t.Run(change, func(t *testing.T) {
			testUltraConcurrentReplacement(t, change)
		})
	}
}

func testUltraConcurrentReplacement(t *testing.T, change string) {
	h, _, pd := ultraDiscovery(t)
	s := h.service
	blocked, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	runtime := &registrationInterleaveRuntime{onRead: func() {
		if reads.Add(1) == 1 {
			close(blocked)
			<-release
		}
	}}
	a := h.register(&coreauth.Auth{ID: "ultra-interleave.json", Provider: "google-ultra", Runtime: runtime, Status: coreauth.StatusActive, Attributes: map[string]string{"auth_kind": "oauth"}}, "gemini-existing")
	now := time.Now().Add(-time.Minute)
	pd.serveListings("", now, ultraPlan("gemini-old"))
	go func() {
		defer close(done)
		s.refreshProvimuxReadingsNow(t.Context(), s.currentConfig())
	}()
	select {
	case <-blocked:
	case <-time.After(5 * time.Second):
		close(release)
		t.Fatal("first registration did not reach the publication fence")
	}
	switch change {
	case "exclusions":
		next := *s.currentConfig()
		next.OAuthExcludedModels = map[string][]string{"google-ultra": {"gemini-hidden"}}
		s.commitConfigUpdate(&next)
	case "disable":
		disabled := a.Clone()
		disabled.Disabled, disabled.Status = true, coreauth.StatusDisabled
		s.applyCoreAuthAddOrUpdate(t.Context(), disabled)
	case "remove":
		s.applyCoreAuthRemoval(t.Context(), a.ID)
	}
	pd.serveListings("", now.Add(time.Second), ultraPlan("gemini-new", "gemini-hidden"))
	s.refreshProvimuxReadingsNow(t.Context(), s.currentConfig())
	close(release)
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("blocked refresh did not finish")
	}
	if change == "exclusions" {
		ultraRegistered(t, a, "gemini-new")
		if reads.Load() < 5 {
			t.Fatalf("expected registration retry on snapshot replacement, got %d reads", reads.Load())
		}
	} else {
		ultraRegistered(t, a)
		current, found := s.coreManager.GetByID(a.ID)
		if change == "disable" && (!found || !current.Disabled) || change == "remove" && found {
			t.Fatalf("concurrent %s did not persist", change)
		}
	}
	held, _ := s.ProvimuxReadings()
	if held != provimuxActiveReadings.heldCatalog() {
		t.Fatal("stale status snapshot")
	}
}
