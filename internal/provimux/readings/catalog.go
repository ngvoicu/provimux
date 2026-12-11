package readings

import (
	"fmt"
	"slices"
)

type offerKey struct{ provider, id string }

// Catalog is an immutable, complete selection of a publication. Lookup and
// Offers return borrowed views that callers must treat as read-only.
type Catalog struct {
	snapshot Snapshot
	readings map[Ref]*Reading
	listings map[string][]Offer
	sentIDs  map[offerKey]Ref
	raw      rawAssets // the assets as received, for the v2 mirror (raw.go)
}

func (c *Catalog) Snapshot() Snapshot {
	if c == nil {
		return Snapshot{}
	}
	return c.snapshot
}

func (c *Catalog) Lookup(ref Ref) (*Reading, bool) {
	if c == nil {
		return nil, false
	}
	reading, ok := c.readings[ref]
	return reading, ok
}

// Offers reports false if no listing is available. A known empty listing returns [] and true.
func (c *Catalog) Offers(provider string) ([]Offer, bool) {
	if c == nil {
		return nil, false
	}
	offers, ok := c.listings[provider]
	return offers, ok
}

// ResolveOffer finds a billing identity from an exact, unambiguous linked
// offer ID, alias or variant observed on the named provider.
func (c *Catalog) ResolveOffer(provider, id string) (*Reading, bool) {
	if c == nil {
		return nil, false
	}
	return c.Lookup(c.sentIDs[offerKey{provider, id}])
}

func newCatalog(snapshot Snapshot) *Catalog {
	return &Catalog{snapshot, map[Ref]*Reading{}, map[string][]Offer{}, map[offerKey]Ref{}, rawAssets{}}
}

// BuildCatalog validates and constructs an immutable Catalog from provider
// reading sets.
func BuildCatalog(snapshot Snapshot, providers ...ProviderReadings) (*Catalog, error) {
	c := newCatalog(snapshot)
	for _, p := range providers {
		if err := c.addProvider(p.Provider, p); err != nil {
			return nil, err
		}
	}
	return c, nil
}

func (c *Catalog) addProvider(provider string, data ProviderReadings) error {
	if provider != data.Provider {
		return fmt.Errorf("provider identity differs from asset path")
	}
	offers := []Offer{}
	for i := range data.Readings {
		r := &data.Readings[i]
		ref := Ref(provider + "/" + r.Model)
		if r.Provider != provider || c.readings[ref] != nil {
			return fmt.Errorf("invalid or duplicate reading %q", ref)
		}
		if err := r.validate(); err != nil {
			return fmt.Errorf("%s: %w", ref, err)
		}
		c.readings[ref] = r
		for _, offer := range r.Offers {
			if data.Listing == nil {
				return fmt.Errorf("%s: offer without listing", ref)
			}
			offers = append(offers, offer)
			if offer.Entry == nil {
				continue
			}
			if !r.Entry || offer.Entry.Provider != provider || offer.Entry.Model != r.Model {
				return fmt.Errorf("%s: offer %q links outside its entry", ref, offer.ID)
			}
			c.addSentID(provider, offer.ID, ref)
			for _, ids := range [][]string{offer.Aliases, offer.Variants} {
				for _, id := range ids {
					c.addSentID(provider, id, ref)
				}
			}
		}
	}
	if data.Listing != nil {
		slices.SortFunc(offers, func(a, b Offer) int { return a.Position - b.Position })
		for position, offer := range offers {
			if offer.Position != position {
				return fmt.Errorf("missing or duplicate offer position %d", position)
			}
		}
		c.listings[provider] = offers
	}
	return nil
}

func (c *Catalog) addSentID(provider, id string, ref Ref) {
	if id == "" {
		return
	}
	key := offerKey{provider, id}
	if previous, ok := c.sentIDs[key]; ok && previous != ref {
		ref = ""
	}
	c.sentIDs[key] = ref
}
