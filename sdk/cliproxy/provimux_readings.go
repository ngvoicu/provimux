package cliproxy

import (
	"context"
	"net/http"
	"path/filepath"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/util"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

// ProvimuxReadingsStatus describes the current service-owned refresh generation.
type ProvimuxReadingsStatus struct {
	Enabled, Refreshing bool
	CheckedAt, Next     time.Time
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
	config     readingsConfig
	client     *readings.Client
	status     ProvimuxReadingsStatus
	failures   int

	// Tests inject a transport and can use the fixture directory.
	transport http.RoundTripper
	providers []string
}

type readingsConfig struct {
	on    bool
	root  string
	proxy string
}

// ProvimuxReadings returns the immutable catalog held by this service and its refresh status.
func (s *Service) ProvimuxReadings() (*readings.Catalog, ProvimuxReadingsStatus) {
	st := &s.readingsRefresh
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.client == nil || st.ctx.Err() != nil {
		return nil, st.status
	}
	return st.client.Held(), st.status
}

func (s *Service) startProvimuxReadings(ctx context.Context, cfg *config.Config) {
	st := &s.readingsRefresh
	st.mu.Lock()
	st.ctx, st.cancel = context.WithCancel(ctx)
	st.wake = make(chan struct{}, 1)
	st.mu.Unlock()
	s.configureProvimuxReadings(cfg)
	go st.run()
}

func (s *Service) configureProvimuxReadings(cfg *config.Config) {
	st := &s.readingsRefresh
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.ctx == nil || st.ctx.Err() != nil {
		return
	}
	var next readingsConfig
	if cfg != nil && provimuxPublishedListsOn(cfg) && (!testing.Testing() || st.transport != nil) {
		next.on = true
		if dir := modellists.Dir(s.configPath); dir != "" {
			next.root = filepath.Dir(dir)
		}
		next.proxy = cfg.ProxyURL
	}
	if next == st.config {
		return
	}
	if st.stopRound != nil {
		st.stopRound()
	}
	st.generation++
	st.config = next
	st.client = nil
	st.status = ProvimuxReadingsStatus{Enabled: next.on}
	st.failures = 0
	if next.on {
		st.round, st.stopRound = context.WithCancel(st.ctx)
		transport := st.transport
		if transport == nil {
			transport = util.SetProxy(&cfg.SDKConfig, &http.Client{}).Transport
		}
		providers := st.providers
		if providers == nil {
			providers = append(modellists.EntryProviders(), modellists.ListingProviders()...)
			slices.Sort(providers)
			providers = slices.Compact(providers)
		}
		generation := st.generation
		st.client, st.status.Err = readings.NewClient(readings.Options{
			CacheRoot: next.root, Transport: transport, Providers: providers, Now: liveModelListNow,
			Commit: func(commit func()) bool {
				st.mu.Lock()
				defer st.mu.Unlock()
				if st.generation != generation || st.round.Err() != nil {
					return false
				}
				commit()
				return true
			},
		})
		if st.client != nil {
			st.status.Err = st.client.CacheLoadError()
		}
	}
	st.signal()
}

func (st *readingsRefresh) signal() {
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
	st := &s.readingsRefresh
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.cancel != nil {
		st.cancel()
	}
	st.generation++
	st.client = nil
	st.status = ProvimuxReadingsStatus{}
}

func (st *readingsRefresh) run() {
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
		st.refresh(force)
		timer.Reset(provimuxPublishedScan)
	}
}

func (st *readingsRefresh) refresh(force bool) {
	st.mu.Lock()
	ctx, client, generation := st.round, st.client, st.generation
	if client == nil || ctx.Err() != nil || !force && liveModelListNow().Before(st.status.Next) {
		st.mu.Unlock()
		return
	}
	st.status.Refreshing = true
	st.mu.Unlock()

	err := client.Refresh(ctx)
	now := liveModelListNow().UTC()
	st.mu.Lock()
	defer st.mu.Unlock()
	if st.generation != generation || ctx.Err() != nil {
		return
	}
	st.status.Refreshing = false
	st.status.Err = err
	wait := provimuxPublishedInterval
	if err != nil {
		if st.failures < len(provimuxPublishedBackoff) {
			wait = provimuxPublishedBackoff[st.failures]
			st.failures++
		}
	} else {
		st.status.CheckedAt = now
		st.failures = 0
	}
	st.status.Next = now.Add(wait)
}
