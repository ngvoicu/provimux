package cliproxy

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/handlers/management"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
	log "github.com/sirupsen/logrus"
)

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
		provimuxActiveReadings.set(st, true, cur, fromCache, fetchedAt, failure)
		st.mu.Unlock()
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
	// Publish the management view in generation order. Registry work runs unlocked.
	provimuxActiveReadings.set(st, true, cur, fromCache, fetchedAt, nil)
	st.mu.Unlock()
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
		if section == "google-ultra" {
			// Membership depends on the ordered plan, including variants,
			// APIs and access. A cold start differs from a held empty plan.
			before, had := prev.Readings(provider)
			after, has := cur.Readings(provider)
			if (prev == nil) != (cur == nil) || had != has || !reflect.DeepEqual(before, after) {
				sections = append(sections, section)
			}
			continue
		}
		prevRows, prevOK := provimuxGapRows(prev, provider)
		curRows, curOK := provimuxGapRows(cur, provider)
		if prevOK != curOK || !reflect.DeepEqual(prevRows, curRows) {
			sections = append(sections, section)
		}
	}
	return sections
}
