package cliproxy

import (
	"context"
	"errors"
	"net/http"
	"sync"
	"sync/atomic"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/handlers/management"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/buildinfo"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
	log "github.com/sirupsen/logrus"
)

// Provimux: providers.dev's listings (model-lists.md step P3, sections 5.1 to 5.4), held for the entries the
// request-to-provider map can name. They are read for the entry a route names (modellists.ValuesOf: a limit its
// summary lacks, its levels and kinds of input; modellists.ListedEntryOf: which entry a Devin request id is), and for
// nothing else: no listing value is registered as a model's, and which models a login offers is its live list, else
// the catalog.
//
// Start never waits for providers.dev: the last accepted document is read from disk with the live
// lists, and the fetch runs in the background, at start, every 6 hours and on
// POST /v8/management/models/refresh. A 304 changes nothing. After a failure: 10 minutes, then
// 1 hour, then the normal 6 hours; the held document stays. The same round also asks for the
// entries' summaries, on its own schedule (provimux_figures.go).

const (
	provimuxPublishedInterval = 6 * time.Hour
	provimuxPublishedScan     = 10 * time.Minute
)

// provimuxPublishedBackoff is the wait after the 1st, 2nd, ... consecutive failure; past the end, the
// normal interval.
var provimuxPublishedBackoff = []time.Duration{10 * time.Minute, time.Hour}

// provimuxPublishedBase is providers.dev's listings resource; tests point it at a test server.
var provimuxPublishedBase = modellists.PublishedURL

var provimuxPublishedFetchTimeout = 30 * time.Second

type provimuxPublishedStore struct {
	on atomic.Bool // models.published-lists, outside home mode; set from the service's config

	mu         sync.Mutex
	doc        *modellists.Document
	fromCache  bool
	cacheRead  bool
	failure    *management.ProvimuxLiveListFailure
	failures   int       // consecutive
	next       time.Time // the next fetch is due
	wake       chan struct{}
	running    atomic.Bool
	fetching   sync.Mutex // one fetch at a time
	lastLogged string     // dataset version of the last accepted-document line
}

var provimuxPublished = &provimuxPublishedStore{wake: make(chan struct{}, 1)}

// provimuxPublishedListsOn is the option for this process: on, outside home mode.
func provimuxPublishedListsOn(cfg *config.Config) bool {
	if cfg == nil {
		return registry.CatalogSources{}.PublishedListsOn()
	}
	return cfg.Models.PublishedListsOn() && !cfg.Home.Enabled
}

// setDocLocked installs a document. Callers hold mu.
func (st *provimuxPublishedStore) setDocLocked(doc *modellists.Document, fromCache bool) {
	st.doc, st.fromCache = doc, fromCache
}

// held is the held document for modellists' readers: nil with the switch off or nothing held.
func (st *provimuxPublishedStore) held() *modellists.Document {
	if !st.on.Load() {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	return st.doc
}

// loadCache reads the disk copy once, before any request. A damaged or foreign file is ignored with
// one warning (by the store).
func (st *provimuxPublishedStore) loadCache(cache *modellists.Store) {
	if cache == nil {
		return
	}
	st.mu.Lock()
	if st.cacheRead || st.doc != nil {
		st.cacheRead = true
		st.mu.Unlock()
		return
	}
	st.cacheRead = true
	st.mu.Unlock()
	doc, err := cache.ReadPublished()
	if err != nil || doc == nil {
		return
	}
	st.mu.Lock()
	if st.doc != nil { // a fetch finished meanwhile
		st.mu.Unlock()
		return
	}
	st.setDocLocked(doc, true)
	st.mu.Unlock()
	log.Infof("model lists from providers.dev: dataset %s of %s, %d listings, read from the disk cache",
		provimuxShortVersion(doc.DatasetVersion), doc.GeneratedAt.UTC().Format(time.DateOnly), len(doc.Listings))
}

func (st *provimuxPublishedStore) request() {
	st.mu.Lock()
	st.next = time.Time{}
	st.mu.Unlock()
	provimuxFigures.request() // the round's second request (prices-and-cache.md 6.2)
	select {
	case st.wake <- struct{}{}:
	default:
	}
}

// due reports whether a fetch should run now.
func (st *provimuxPublishedStore) due(now time.Time) bool {
	st.mu.Lock()
	defer st.mu.Unlock()
	return !now.Before(st.next)
}

// runPublishedListRefresh is the background fetcher. It never blocks the start.
func (s *Service) runPublishedListRefresh(ctx context.Context) {
	if !provimuxPublished.running.CompareAndSwap(false, true) {
		return
	}
	defer provimuxPublished.running.Store(false)
	timer := time.NewTimer(0)
	defer timer.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-provimuxPublished.wake:
		case <-timer.C:
			timer.Reset(provimuxPublishedScan)
		}
		s.provimuxPublishedRound(ctx)
	}
}

// provimuxPublishedRound is one round: the switch, then the listings and the figures when each is due.
func (s *Service) provimuxPublishedRound(ctx context.Context) {
	cfg := s.currentConfig()
	on := provimuxPublishedListsOn(cfg)
	provimuxSetPublishedOn(on)
	if !on {
		return
	}
	// The figures' disk copy is held before any request of the round (prices-and-cache.md 6.2).
	provimuxFigures.loadCache(liveModelLists.cache.Load())
	if provimuxPublished.due(liveModelListNow()) {
		s.refreshPublishedLists(ctx, cfg)
	}
	s.provimuxFiguresRound(ctx, cfg) // the round's second request, with its own due time and back-off
}

// refreshPublishedLists sends the one request and applies its answer.
func (s *Service) refreshPublishedLists(ctx context.Context, cfg *config.Config) {
	st := provimuxPublished
	st.fetching.Lock()
	defer st.fetching.Unlock()
	st.mu.Lock()
	held := st.doc
	st.mu.Unlock()
	etag := ""
	if held != nil {
		etag = held.ETag
	}
	client := &http.Client{}
	if cfg != nil {
		util.SetProxy(&cfg.SDKConfig, client)
	}
	fetchCtx, cancel := context.WithTimeout(ctx, provimuxPublishedFetchTimeout)
	defer cancel()
	now := liveModelListNow()
	result, err := modellists.Fetch(fetchCtx, client, provimuxPublishedBase, etag, "provimux/"+buildinfo.DisplayVersion(), now)
	if ctx.Err() != nil {
		return
	}
	var merged *modellists.Document
	if err == nil && !result.NotModified {
		merged, _, err = modellists.Accept(held, result.Document)
	}
	if err != nil {
		s.provimuxPublishedFailed(err, held, now)
		return
	}
	st.mu.Lock()
	st.failure, st.failures = nil, 0
	st.next = now.Add(provimuxPublishedInterval)
	if result.NotModified {
		// 304: the held document is current. Nothing else changes.
		st.fromCache = false
		st.mu.Unlock()
		return
	}
	st.setDocLocked(merged, false)
	logged := st.lastLogged == merged.DatasetVersion
	st.lastLogged = merged.DatasetVersion
	st.mu.Unlock()
	if cache := liveModelLists.cache.Load(); cache != nil {
		_ = cache.WritePublished(merged)
	}
	if !logged {
		log.Infof("model lists from providers.dev: dataset %s of %s, %d listings", provimuxShortVersion(merged.DatasetVersion),
			merged.GeneratedAt.UTC().Format(time.DateOnly), len(merged.Listings))
	}
	for _, provider := range result.Bad {
		if _, kept := merged.Listings[provider]; kept {
			log.Warnf("model lists from providers.dev: listing %s missing or not valid; keeping the held one", provider)
		} else {
			log.Debugf("model lists from providers.dev: no listing %s yet", provider)
		}
	}
}

func (s *Service) provimuxPublishedFailed(err error, held *modellists.Document, now time.Time) {
	st := provimuxPublished
	category, status := modellists.FailureNetwork, 0
	var fetchErr *modellists.FetchError
	switch {
	case errors.As(err, &fetchErr):
		category, status = fetchErr.Category, fetchErr.Status
	case errors.Is(err, modellists.ErrOlder):
		category = modellists.FailureResponse
	}
	st.mu.Lock()
	st.failure = &management.ProvimuxLiveListFailure{At: now, Category: category, HTTPStatus: status}
	wait := provimuxPublishedInterval
	if st.failures < len(provimuxPublishedBackoff) {
		wait = provimuxPublishedBackoff[st.failures]
	}
	st.failures++
	st.next = now.Add(wait)
	st.mu.Unlock()
	kept := "no providers.dev list is held"
	if held != nil {
		kept = "keeping dataset " + provimuxShortVersion(held.DatasetVersion) + " of " + held.GeneratedAt.UTC().Format(time.DateOnly)
	}
	text := provimuxLiveFailureText(category, status)
	if errors.Is(err, modellists.ErrOlder) {
		text += ", older than the held document"
	}
	log.Warnf("model lists from providers.dev: fetch failed (%s); %s", text, kept)
}

func provimuxShortVersion(version string) string {
	if len(version) > 8 {
		return version[:8] + "…"
	}
	if version == "" {
		return "?"
	}
	return version
}

// provimuxPublishedStateOf reports the held document for the status endpoint.
func provimuxPublishedStateOf() management.ProvimuxPublishedState {
	st := provimuxPublished
	st.mu.Lock()
	defer st.mu.Unlock()
	state := management.ProvimuxPublishedState{State: "none", FromCache: st.fromCache}
	if st.failure != nil {
		failure := *st.failure
		state.Failure = &failure
	}
	if st.doc != nil {
		state.State = "held"
		state.DatasetVersion = st.doc.DatasetVersion
		state.GeneratedAt = st.doc.GeneratedAt
		state.FetchedAt = st.doc.FetchedAt
	}
	return state
}

func init() {
	management.SetProvimuxPublishedStateSource(provimuxPublishedStateOf)
	modellists.SetListingsHeld(provimuxPublished.held)
}

// provimuxSetPublishedOn sets the option for this process; true when it changed.
func provimuxSetPublishedOn(on bool) bool {
	return provimuxPublished.on.Swap(on) != on
}

// provimuxPrepareModelLists runs before a login's models are read from the catalog: it opens the disk
// cache (and with it providers.dev's last accepted document) and sets the option for this process.
func (s *Service) provimuxPrepareModelLists(cfg *config.Config) {
	s.openLiveModelListCache()
	provimuxSetPublishedOn(provimuxPublishedListsOn(cfg))
}
