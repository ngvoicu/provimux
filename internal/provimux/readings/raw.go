package readings

import (
	"bytes"
	"slices"
	"strings"
)

// RawAsset is a held v2 asset exactly as providers.dev sent it: the body's bytes and the validator that came
// with them, nil when the response carried none that is valid. The read-only v2 mirror serves it verbatim.
// Callers must treat it as read-only.
type RawAsset struct {
	ETag *string
	Body []byte
}

// rawAssets are a catalog's own copies of the assets it was built from: /meta and each provider it validated.
type rawAssets struct {
	meta      RawAsset
	providers map[string]RawAsset
}

// keepRaw copies meta and the asset of each validated provider in ids into the catalog, so no later refresh or
// cache write can change what a reader of this snapshot holds. A key of providers outside ids is never kept. When
// exact is false (a legacy format: 1 cache without exact wire bytes), strong validators are weakened so callers
// are not misled over potentially compacted JSON.
func (c *Catalog) keepRaw(meta asset, providers map[string]asset, ids []string, exact bool) {
	c.raw = rawAssets{meta: copyRaw(meta, exact), providers: make(map[string]RawAsset, len(ids))}
	for _, id := range ids {
		c.raw.providers[id] = copyRaw(providers[id], exact)
	}
}

// copyRaw copies the body and the validated ETag. The body is clipped, so a reader's append never writes into it.
func copyRaw(a asset, exact bool) RawAsset {
	raw := RawAsset{Body: slices.Clip(bytes.Clone(a.Body))}
	if value := validator(a.ETag); value != "" {
		if !exact && !strings.HasPrefix(value, "W/") {
			value = "W/" + value
		}
		raw.ETag = &value
	}
	return raw
}

// RawMeta returns the held /meta asset, false when the catalog holds none.
func (c *Catalog) RawMeta() (RawAsset, bool) {
	if c == nil {
		return RawAsset{}, false
	}
	return heldRaw(c.raw.meta)
}

// RawProvider returns the held readings asset of provider id, false when the catalog holds none for it.
func (c *Catalog) RawProvider(id string) (RawAsset, bool) {
	if c == nil {
		return RawAsset{}, false
	}
	return heldRaw(c.raw.providers[id])
}

func heldRaw(raw RawAsset) (RawAsset, bool) {
	if len(raw.Body) == 0 {
		return RawAsset{}, false
	}
	return raw, true
}
