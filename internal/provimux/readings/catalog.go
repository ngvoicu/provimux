package readings

import (
	"fmt"
	"slices"
)

type sentKey struct{ provider, id string }

// Catalog is an immutable, complete selection of a publication. Lookup and
// Readings return borrowed views that callers must treat as read-only.
type Catalog struct {
	snapshot  Snapshot
	readings  map[Ref]*Reading
	providers map[string][]Reading // each provider's readings in its listing order
	sentIDs   map[sentKey]Ref
	raw       rawAssets // the assets as received, for the mirror (raw.go)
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

// Readings returns a provider's readings in its listing order, false when the catalog holds none for it.
func (c *Catalog) Readings(provider string) ([]Reading, bool) {
	if c == nil {
		return nil, false
	}
	readings, ok := c.providers[provider]
	return readings, ok
}

// ResolveSent finds the billing identity of a model ID sent to the named provider: the catalog entry whose model
// ID or fixed-effort variant it is, when exactly one is. A listing-only model is never a billing identity.
func (c *Catalog) ResolveSent(provider, id string) (*Reading, bool) {
	if c == nil {
		return nil, false
	}
	return c.Lookup(c.sentIDs[sentKey{provider, id}])
}

func newCatalog(snapshot Snapshot) *Catalog {
	return &Catalog{snapshot, map[Ref]*Reading{}, map[string][]Reading{}, map[sentKey]Ref{}, rawAssets{}}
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
	if _, held := c.providers[provider]; held {
		return fmt.Errorf("duplicate provider %q", provider)
	}
	readings := slices.Clone(data.Readings)
	for i := range readings {
		r := &readings[i]
		ref := Ref(provider + "/" + r.Model)
		if c.readings[ref] != nil {
			return fmt.Errorf("duplicate reading %q", ref)
		}
		r.Provider = provider
		r.Cache.expand()
		if err := r.validate(); err != nil {
			return fmt.Errorf("%s: %w", ref, err)
		}
		c.readings[ref] = r
		if r.ListingOnly {
			continue
		}
		c.addSentID(provider, r.Model, ref)
		for _, id := range r.Variants {
			c.addSentID(provider, id, ref)
		}
	}
	c.providers[provider] = readings
	return nil
}

func (c *Catalog) addSentID(provider, id string, ref Ref) {
	if id == "" {
		return
	}
	key := sentKey{provider, id}
	if previous, ok := c.sentIDs[key]; ok && previous != ref {
		ref = ""
	}
	c.sentIDs[key] = ref
}

// expand applies the wire's cache shorthands: an omitted cache is unknown; support "no" has zero-second short
// and long profiles and no regime; support "yes" without profiles is a bare implicit cache; profiles without
// regimes always take the short profile.
func (c *Cache) expand() {
	switch c.Support {
	case "":
		*c = Cache{Support: "unknown"}
	case "no":
		none := Profile{RetentionS: new(int64(0)), RelyOnS: new(int64(0))}
		*c = Cache{Support: "no", ShortProfile: new("short"), LongProfile: new("long"), Profiles: map[string]Profile{"short": none, "long": none}}
	default:
		if c.Support == "yes" && c.Profiles == nil {
			c.ShortProfile, c.Profiles = new("implicit"), map[string]Profile{"implicit": {}}
		}
		if c.Regimes == nil && c.ShortProfile != nil {
			c.Regimes = CacheTable{{Value: c.ShortProfile}}
		}
	}
}
