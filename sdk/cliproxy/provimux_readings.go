package cliproxy

import (
	"context"
	"net/http"
	"path/filepath"
	"sync"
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
	return readings.NewClient(readings.Options{
		CacheRoot:    next.root,
		Transport:    transport,
		Providers:    st.providers,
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
	// Once running, only configureProvimuxReadings may replace the client.
	// An in-flight registration can still carry the previous configuration.
	if st.prepared && st.ctx != nil {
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
	provimuxActiveReadings.set(st, next.on, held, fromCache, fetchedAt, nil)
	st.mu.Unlock()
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
	provimuxActiveReadings.set(st, next.on, held, fromCache, fetchedAt, nil)
	st.signal()
	st.mu.Unlock()
	registry.ProvimuxCatalogOverlayChanged()
	if prevOn != next.on {
		s.provimuxPublishedChanged(provimuxAllSections())
	} else if sections := provimuxChangedListingSections(prevCatalog, held); len(sections) > 0 {
		s.provimuxPublishedChanged(sections)
	}
}
