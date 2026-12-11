package cliproxy

import (
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/handlers/management"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
)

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
