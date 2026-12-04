package cliproxy

import (
	"context"
	"errors"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/handlers/management"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/buildinfo"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
	log "github.com/sirupsen/logrus"
)

const (
	provimuxPublishedInterval = 6 * time.Hour
	provimuxPublishedScan     = 10 * time.Minute
)

// provimuxPublishedBackoff is the wait after the 1st, 2nd, ... consecutive failure; past the end, the
// normal interval.
var provimuxPublishedBackoff = []time.Duration{10 * time.Minute, time.Hour}

// ProvimuxReadingsStatus describes the current service-owned refresh generation.
type ProvimuxReadingsStatus struct {
	Enabled, Refreshing bool
	FromCache           bool
	FetchedAt           time.Time
	CheckedAt, Next     time.Time
	Failure             *management.ProvimuxLiveListFailure
	Err                 error
}

type readingsRefresh struct {
	mu         sync.Mutex
	ctx        context.Context
	cancel     context.CancelFunc
	round      context.Context
	stopRound  context.CancelFunc
	wake       chan struct{}
	generation uint64
	prepared   bool
	config     readingsConfig
	client     *readings.Client
	status     ProvimuxReadingsStatus
	failures   int
	lastLogged string

	// Tests inject a transport, timeout, and optional fixture directory provider set.
	transport    http.RoundTripper
	assetTimeout time.Duration
	providers    []string
}

type readingsConfig struct {
	on    bool
	root  string
	proxy string
}

// provimuxActiveReadings holds the single active readings catalog view read by the
// process-level registry overlay, learned-model composition, and management status endpoint.
var provimuxActiveReadings = &provimuxReadingsView{}

type provimuxReadingsView struct {
	mu        sync.Mutex
	owner     *readingsRefresh
	on        bool
	catalog   *readings.Catalog
	index     map[string]map[string]*readings.Offer
	fromCache bool
	fetchedAt time.Time
	failure   *management.ProvimuxLiveListFailure
}

func (v *provimuxReadingsView) set(owner *readingsRefresh, on bool, catalog *readings.Catalog, fromCache bool, fetchedAt time.Time, failure *management.ProvimuxLiveListFailure) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.owner = owner
	v.on = on
	v.fromCache = fromCache
	v.fetchedAt = fetchedAt
	if failure != nil {
		copied := *failure
		v.failure = &copied
	} else {
		v.failure = nil
	}
	if catalog != v.catalog {
		v.catalog = catalog
		v.index = buildProvimuxOfferIndex(catalog)
	}
}

func (v *provimuxReadingsView) setOn(on bool) bool {
	v.mu.Lock()
	changed := v.on != on
	v.on = on
	v.mu.Unlock()
	if changed {
		registry.ProvimuxCatalogOverlayChanged()
	}
	return changed
}

func (v *provimuxReadingsView) clearOwner(owner *readingsRefresh) {
	v.mu.Lock()
	if v.owner != owner {
		v.mu.Unlock()
		return
	}
	v.owner = nil
	v.on = false
	v.catalog = nil
	v.index = nil
	v.fromCache = false
	v.fetchedAt = time.Time{}
	v.failure = nil
	v.mu.Unlock()
	registry.ProvimuxCatalogOverlayChanged()
}

func (v *provimuxReadingsView) heldCatalog() *readings.Catalog {
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.on {
		return nil
	}
	return v.catalog
}

func (v *provimuxReadingsView) lookupOffer(section, id string) *readings.Offer {
	provider := modellists.ListingProvider(section)
	if provider == "" {
		return nil
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if !v.on || v.catalog == nil {
		return nil
	}
	if offer := v.index[provider][provimuxPublishedKey(provider, id)]; offer != nil {
		copied := *offer
		return &copied
	}
	return nil
}

func (v *provimuxReadingsView) status() management.ProvimuxReadingsState {
	v.mu.Lock()
	defer v.mu.Unlock()
	state := management.ProvimuxReadingsState{State: "none", FromCache: v.fromCache}
	if v.failure != nil {
		failure := *v.failure
		state.Failure = &failure
	}
	if v.catalog != nil {
		snap := v.catalog.Snapshot()
		state.State = "held"
		state.DatasetVersion = snap.DatasetVersion
		if generated, err := time.Parse(time.RFC3339Nano, string(snap.GeneratedAt)); err == nil {
			state.GeneratedAt = generated.UTC()
		}
		state.FetchedAt = v.fetchedAt
	}
	return state
}

func buildProvimuxOfferIndex(catalog *readings.Catalog) map[string]map[string]*readings.Offer {
	if catalog == nil {
		return nil
	}
	index := map[string]map[string]*readings.Offer{}
	for _, provider := range modellists.ListingProviders() {
		offers, ok := catalog.Offers(provider)
		if !ok {
			continue
		}
		byKey := map[string]*readings.Offer{}
		for i := range offers {
			offer := offers[i]
			offerCopy := offer
			for _, id := range append([]string{offer.ID}, offer.Aliases...) {
				key := provimuxPublishedKey(provider, id)
				if _, dup := byKey[key]; key != "" && !dup {
					byKey[key] = &offerCopy
				}
			}
		}
		index[provider] = byKey
	}
	return index
}

func provimuxReadingsStateOf() management.ProvimuxReadingsState {
	return provimuxActiveReadings.status()
}

func init() {
	management.SetProvimuxReadingsStateSource(provimuxReadingsStateOf)
}

// ProvimuxReadings returns the immutable catalog held by this service and its refresh status.
func (s *Service) ProvimuxReadings() (*readings.Catalog, ProvimuxReadingsStatus) {
	st := &s.readingsRefresh
	st.mu.Lock()
	defer st.mu.Unlock()
	status := st.status
	if status.Failure != nil {
		copied := *status.Failure
		status.Failure = &copied
	}
	if st.client == nil || (st.ctx != nil && st.ctx.Err() != nil) {
		return nil, status
	}
	return st.client.Held(), status
}

func (s *Service) readingsConfigFor(cfg *config.Config) readingsConfig {
	var next readingsConfig
	if cfg != nil && provimuxPublishedListsOn(cfg) {
		next.on = true
		if dir := modellists.Dir(s.configPath); dir != "" {
			next.root = filepath.Dir(dir)
		}
		next.proxy = cfg.ProxyURL
	}
	return next
}

func (s *Service) newReadingsClientLocked(cfg *config.Config, next readingsConfig, generation uint64) (*readings.Client, error) {
	st := &s.readingsRefresh
	transport := st.transport
	if transport == nil && cfg != nil {
		transport = util.SetProxy(&cfg.SDKConfig, &http.Client{}).Transport
	}
	providers := st.providers
	if providers == nil {
		providers = append(modellists.EntryProviders(), modellists.ListingProviders()...)
		slices.Sort(providers)
		providers = slices.Compact(providers)
	}
	return readings.NewClient(readings.Options{
		CacheRoot:    next.root,
		Transport:    transport,
		Providers:    providers,
		Now:          func() time.Time { return liveModelListNow() },
		UserAgent:    "provimux/" + buildinfo.DisplayVersion(),
		AssetTimeout: st.assetTimeout,
		Commit: func(commit func()) bool {
			st.mu.Lock()
			defer st.mu.Unlock()
			if st.generation != generation || (st.round != nil && st.round.Err() != nil) {
				return false
			}
			commit()
			return true
		},
	})
}

// prepareProvimuxReadings reads the validated disk snapshot once before the first model registration
// of a start without triggering any network I/O.
func (s *Service) prepareProvimuxReadings(cfg *config.Config) {
	if s == nil {
		return
	}
	next := s.readingsConfigFor(cfg)
	st := &s.readingsRefresh
	st.mu.Lock()
	if st.ctx != nil && st.ctx.Err() != nil {
		st.mu.Unlock()
		return
	}
	if st.prepared && st.config == next {
		st.mu.Unlock()
		provimuxActiveReadings.setOn(next.on)
		return
	}
	if st.stopRound != nil {
		st.stopRound()
		st.stopRound = nil
		st.round = nil
	}
	st.generation++
	st.prepared = true
	st.config = next
	st.client = nil
	st.status = ProvimuxReadingsStatus{Enabled: next.on}
	st.failures = 0
	var (
		held      *readings.Catalog
		fromCache bool
		fetchedAt time.Time
	)
	if next.on {
		if st.ctx != nil {
			st.round, st.stopRound = context.WithCancel(st.ctx)
		}
		st.client, st.status.Err = s.newReadingsClientLocked(cfg, next, st.generation)
		if st.client != nil {
			st.status.Err = st.client.CacheLoadError()
			held = st.client.Held()
			fromCache, fetchedAt = st.client.State()
			st.status.FromCache = fromCache
			st.status.FetchedAt = fetchedAt
		}
	}
	st.mu.Unlock()
	provimuxActiveReadings.set(st, next.on, held, fromCache, fetchedAt, nil)
	registry.ProvimuxCatalogOverlayChanged()
	if held != nil && fromCache {
		snap := held.Snapshot()
		log.Infof("readings from providers.dev: dataset %s of %s, read from the disk cache",
			provimuxShortVersion(snap.DatasetVersion), provimuxSnapshotDate(snap.GeneratedAt))
	}
}

func (s *Service) startProvimuxReadings(ctx context.Context, cfg *config.Config) {
	st := &s.readingsRefresh
	st.mu.Lock()
	st.ctx, st.cancel = context.WithCancel(ctx)
	st.wake = make(chan struct{}, 1)
	st.mu.Unlock()
	registry.SetProvimuxReadingsRefreshHook(s.requestProvimuxReadings)
	s.configureProvimuxReadings(cfg)
	go st.run(s)
}

func (s *Service) configureProvimuxReadings(cfg *config.Config) {
	st := &s.readingsRefresh
	st.mu.Lock()
	if st.ctx == nil || st.ctx.Err() != nil {
		st.mu.Unlock()
		return
	}
	next := s.readingsConfigFor(cfg)
	if st.prepared && next == st.config {
		if next.on && st.round == nil {
			st.round, st.stopRound = context.WithCancel(st.ctx)
			st.signal()
		}
		st.mu.Unlock()
		return
	}
	if st.stopRound != nil {
		st.stopRound()
		st.stopRound = nil
		st.round = nil
	}
	prevOn := st.config.on
	var prevCatalog *readings.Catalog
	if st.client != nil {
		prevCatalog = st.client.Held()
	}
	st.generation++
	st.prepared = true
	st.config = next
	st.client = nil
	st.status = ProvimuxReadingsStatus{Enabled: next.on}
	st.failures = 0
	var (
		held      *readings.Catalog
		fromCache bool
		fetchedAt time.Time
	)
	if next.on {
		st.round, st.stopRound = context.WithCancel(st.ctx)
		st.client, st.status.Err = s.newReadingsClientLocked(cfg, next, st.generation)
		if st.client != nil {
			st.status.Err = st.client.CacheLoadError()
			held = st.client.Held()
			fromCache, fetchedAt = st.client.State()
			st.status.FromCache = fromCache
			st.status.FetchedAt = fetchedAt
		}
	}
	st.signal()
	st.mu.Unlock()

	provimuxActiveReadings.set(st, next.on, held, fromCache, fetchedAt, nil)
	registry.ProvimuxCatalogOverlayChanged()
	if prevOn != next.on {
		s.provimuxPublishedChanged(provimuxAllSections())
	} else if sections := provimuxChangedListingSections(prevCatalog, held); len(sections) > 0 {
		s.provimuxPublishedChanged(sections)
	}
}

func (st *readingsRefresh) signal() {
	if st.wake == nil {
		return
	}
	select {
	case st.wake <- struct{}{}:
	default:
	}
}

func (s *Service) requestProvimuxReadings() {
	st := &s.readingsRefresh
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.client != nil {
		st.signal()
	}
}

func (s *Service) stopProvimuxReadings() {
	registry.SetProvimuxReadingsRefreshHook(nil)
	st := &s.readingsRefresh
	st.mu.Lock()
	if st.cancel != nil {
		st.cancel()
	}
	st.generation++
	st.prepared = false
	st.config = readingsConfig{}
	st.client = nil
	st.round = nil
	st.stopRound = nil
	st.status = ProvimuxReadingsStatus{}
	st.failures = 0
	st.mu.Unlock()
	provimuxActiveReadings.clearOwner(st)
}

func (st *readingsRefresh) run(s *Service) {
	timer := time.NewTimer(provimuxPublishedScan)
	defer timer.Stop()
	for {
		force := false
		select {
		case <-st.ctx.Done():
			return
		case <-st.wake:
			force = true
		case <-timer.C:
		}
		st.refresh(s, force)
		timer.Reset(provimuxPublishedScan)
	}
}

func (st *readingsRefresh) refresh(s *Service, force bool) {
	st.refreshWithContext(nil, s, force)
}

func (s *Service) refreshProvimuxReadingsNow(ctx context.Context, cfg *config.Config) {
	s.prepareProvimuxReadings(cfg)
	s.readingsRefresh.refreshWithContext(ctx, s, true)
}

func (st *readingsRefresh) refreshWithContext(ctx context.Context, s *Service, force bool) {
	st.mu.Lock()
	if ctx == nil {
		ctx = st.round
	}
	client, generation := st.client, st.generation
	if client == nil || ctx == nil || ctx.Err() != nil ||
		(testing.Testing() && st.transport == nil) ||
		(!force && liveModelListNow().Before(st.status.Next)) {
		st.mu.Unlock()
		return
	}
	prev := client.Held()
	st.status.Refreshing = true
	st.mu.Unlock()

	err := client.Refresh(ctx)
	now := liveModelListNow().UTC()
	st.mu.Lock()
	if st.generation != generation || ctx.Err() != nil {
		st.mu.Unlock()
		return
	}
	st.status.Refreshing = false
	st.status.Err = err
	cur := client.Held()
	fromCache, fetchedAt := client.State()
	st.status.FromCache = fromCache
	st.status.FetchedAt = fetchedAt
	wait := provimuxPublishedInterval
	if err != nil {
		category, httpStatus := provimuxReadingsFailureOf(err)
		failure := &management.ProvimuxLiveListFailure{At: now, Category: category, HTTPStatus: httpStatus}
		st.status.Failure = failure
		if st.failures < len(provimuxPublishedBackoff) {
			wait = provimuxPublishedBackoff[st.failures]
			st.failures++
		}
		st.status.Next = now.Add(wait)
		failureCopy := *failure
		st.mu.Unlock()
		provimuxActiveReadings.set(st, true, cur, fromCache, fetchedAt, &failureCopy)
		if cur != prev {
			registry.ProvimuxCatalogOverlayChanged()
			if sections := provimuxChangedListingSections(prev, cur); len(sections) > 0 {
				s.provimuxPublishedChanged(sections)
			}
		}
		kept := "no providers.dev readings snapshot is held; the vendors' lists and the catalog stay in use"
		if cur != nil {
			snap := cur.Snapshot()
			kept = "keeping dataset " + provimuxShortVersion(snap.DatasetVersion) + " of " + provimuxSnapshotDate(snap.GeneratedAt)
		}
		log.Warnf("readings from providers.dev: fetch failed (%s); %s", provimuxLiveFailureText(category, httpStatus), kept)
		return
	}
	st.status.CheckedAt = now
	st.status.Failure = nil
	st.failures = 0
	st.status.Next = now.Add(wait)
	logged := cur != nil && st.lastLogged == cur.Snapshot().DatasetVersion
	if cur != nil {
		st.lastLogged = cur.Snapshot().DatasetVersion
	}
	st.mu.Unlock()

	provimuxActiveReadings.set(st, true, cur, fromCache, fetchedAt, nil)
	if cur != prev {
		registry.ProvimuxCatalogOverlayChanged()
		if cur != nil && !logged {
			snap := cur.Snapshot()
			log.Infof("readings from providers.dev: dataset %s of %s",
				provimuxShortVersion(snap.DatasetVersion), provimuxSnapshotDate(snap.GeneratedAt))
		}
		if sections := provimuxChangedListingSections(prev, cur); len(sections) > 0 {
			s.provimuxPublishedChanged(sections)
		}
	}
}

func provimuxReadingsFailureOf(err error) (string, int) {
	var fetchErr *readings.FetchError
	if errors.As(err, &fetchErr) {
		return fetchErr.Category, fetchErr.Status
	}
	return readings.FailureNetwork, 0
}

func provimuxSnapshotDate(at readings.Instant) string {
	if parsed, err := time.Parse(time.RFC3339Nano, string(at)); err == nil {
		return parsed.UTC().Format(time.DateOnly)
	}
	return string(at)
}

func provimuxChangedListingSections(prev, cur *readings.Catalog) []string {
	var sections []string
	for _, section := range provimuxAllSections() {
		provider := modellists.ListingProvider(section)
		if provider == "" {
			continue
		}
		prevOffers, prevOK := prev.Offers(provider)
		curOffers, curOK := cur.Offers(provider)
		if prevOK != curOK || !reflect.DeepEqual(prevOffers, curOffers) {
			sections = append(sections, section)
		}
	}
	return sections
}
