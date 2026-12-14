package readings

import (
	"math"
	"strings"
)

// ModelValues holds conservatively combined client-facing limits and capability
// lists derived from one or more providers.dev readings.
type ModelValues struct {
	Window          *int
	MaxOutput       *int
	Levels          []string
	LevelsKnown     bool
	InputKinds      []string
	InputKindsKnown bool
}

// openRouterRoutingSuffixes are OpenRouter's routing shortcuts that resolve to
// the same underlying model entry.
var openRouterRoutingSuffixes = []string{":nitro", ":floor"}

// ResolveEntryModel maps a provider's outbound wire model ID to its canonical
// entry model ID using the held catalog where offer resolution applies (Devin).
func (c *Catalog) ResolveEntryModel(provider, sentModel string) string {
	id := strings.TrimSpace(sentModel)
	if id == "" || id != sentModel {
		return ""
	}
	switch provider {
	case "devin":
		if reading, ok := c.ResolveOffer("devin", id); ok && reading != nil {
			return reading.Model
		}
		if bare, ok := strings.CutPrefix(id, "devin/"); ok {
			if reading, ok := c.ResolveOffer("devin", bare); ok && reading != nil {
				return reading.Model
			}
		}
		return ""
	case "openrouter":
		for _, suffix := range openRouterRoutingSuffixes {
			if trimmed, ok := strings.CutSuffix(id, suffix); ok {
				return trimmed
			}
		}
	}
	return id
}

type readingValues struct {
	window          *int
	output          *int
	levels          []string
	levelsKnown     bool
	inputKinds      []string
	inputKindsKnown bool
}

func positiveInt(v *int64) *int {
	if v == nil || *v <= 0 || *v > math.MaxInt {
		return nil
	}
	n := int(*v)
	return &n
}

// entryOf is ref's reading and the offer that stands for it: the reading's matching offer; with no reading, the
// lowest-positioned offer of that id in its provider's listing. Both nil when c holds neither.
func (c *Catalog) entryOf(ref string) (*Reading, *Offer) {
	if c == nil || ref == "" {
		return nil, nil
	}
	if reading, ok := c.Lookup(Ref(ref)); ok && reading != nil {
		return reading, reading.MatchingOffer()
	}
	provider, model, found := strings.Cut(ref, "/")
	if !found {
		return nil, nil
	}
	offers, _ := c.Offers(provider)
	var offer *Offer
	for i := range offers {
		if offers[i].ID == model && (offer == nil || offers[i].Position < offer.Position) {
			offer = &offers[i]
		}
	}
	return nil, offer
}

func (c *Catalog) valuesOfRef(ref string) readingValues {
	var out readingValues
	reading, offer := c.entryOf(ref)
	if reading != nil {
		out.window = positiveInt(reading.Limits.InputWindow)
		out.output = positiveInt(reading.Limits.MaxOutput)
		api := reading.RecommendedAPI
		if api == nil && len(reading.APIs) == 1 {
			for k := range reading.APIs {
				name := k
				api = &name
			}
		}
		reg := registration(reading, api)
		if reg.InputKinds != nil {
			out.inputKinds = append([]string{}, reg.InputKinds...)
			out.inputKindsKnown = true
		}
		if reg.EffortLevels != nil {
			out.levels = append([]string{}, reg.EffortLevels...)
			out.levelsKnown = true
		}
	}
	if offer != nil {
		if out.window == nil {
			out.window = positiveInt(offer.MaxInput)
			if out.window == nil {
				out.window = positiveInt(offer.ContextWindow)
			}
		}
		if out.output == nil {
			out.output = positiveInt(offer.MaxOutput)
		}
		if !out.levelsKnown && offer.Reasoning != nil {
			if offer.Reasoning.Supported != nil && !*offer.Reasoning.Supported {
				out.levels, out.levelsKnown = []string{}, true
			} else if offer.Reasoning.Levels != nil {
				out.levels, out.levelsKnown = append([]string{}, offer.Reasoning.Levels...), true
			}
		}
		if !out.inputKindsKnown && offer.InputModalities != nil {
			out.inputKinds, out.inputKindsKnown = append([]string{}, offer.InputModalities...), true
		}
	}
	return out
}

// ValuesOf reads the named refs from c and combines them conservatively:
// minimum known limit (unknown if any candidate is missing), and capability
// list intersection in first-candidate order (all explicitly unsupported yields
// [], missing or disjoint yields unknown).
func (c *Catalog) ValuesOf(refs []string) ModelValues {
	if c == nil || len(refs) == 0 {
		return ModelValues{}
	}
	seen := make(map[string]bool, len(refs))
	members := make([]readingValues, 0, len(refs))
	for _, ref := range refs {
		if ref == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		members = append(members, c.valuesOfRef(ref))
	}
	if len(members) == 0 {
		return ModelValues{}
	}
	var out ModelValues
	out.Window = minIntPtr(members, func(m readingValues) *int { return m.window })
	out.MaxOutput = minIntPtr(members, func(m readingValues) *int { return m.output })
	out.Levels, out.LevelsKnown = intersectCapabilities(members, func(m readingValues) ([]string, bool) {
		return m.levels, m.levelsKnown
	})
	out.InputKinds, out.InputKindsKnown = intersectCapabilities(members, func(m readingValues) ([]string, bool) {
		return m.inputKinds, m.inputKindsKnown
	})
	return out
}

func minIntPtr(members []readingValues, get func(readingValues) *int) *int {
	var out *int
	for _, m := range members {
		v := get(m)
		if v == nil {
			return nil
		}
		if out == nil || *v < *out {
			n := *v
			out = &n
		}
	}
	return out
}

func intersectCapabilities(members []readingValues, get func(readingValues) ([]string, bool)) ([]string, bool) {
	first, ok := get(members[0])
	if !ok {
		return nil, false
	}
	allEmpty := len(first) == 0
	for _, m := range members[1:] {
		list, known := get(m)
		if !known {
			return nil, false
		}
		if len(list) != 0 {
			allEmpty = false
		}
	}
	if allEmpty {
		return []string{}, true
	}
	if len(first) == 0 {
		return nil, false
	}
	common := make([]string, 0, len(first))
	seen := make(map[string]bool, len(first))
	for _, item := range first {
		if seen[item] {
			continue
		}
		seen[item] = true
		presentEverywhere := true
		for _, m := range members[1:] {
			list, _ := get(m)
			found := false
			for _, candidate := range list {
				if candidate == item {
					found = true
					break
				}
			}
			if !found {
				presentEverywhere = false
				break
			}
		}
		if presentEverywhere {
			common = append(common, item)
		}
	}
	if len(common) == 0 {
		return nil, false
	}
	return common, true
}
