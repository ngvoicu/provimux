package readings

import (
	"encoding/json"
	"slices"
	"testing"
)

func i64p(v int64) *int64 { return &v }

func valuesTestReading(provider, model string, win, out *int64, levels, inputs []string) Reading {
	perUse := "per_use"
	r := Reading{
		Provider: provider,
		Model:    model,
		Name:     model,
		Entry:    true,
		Limits: Limits{
			InputWindow: win,
			MaxOutput:   out,
		},
		Controls: map[string]Control{
			"cache.retention": {Support: "unsupported"},
			"service_tier":    {Support: "unsupported"},
		},
		Cache: Cache{
			Support: "no",
			Regimes: CacheTable{{Value: nil}},
		},
		Pricing: Pricing{
			Billing: Table[*string]{{Value: &perUse}},
		},
	}
	if levels != nil {
		r.APIs = map[string]API{"responses": {EffortLevels: levels}}
	}
	if inputs != nil {
		r.Modalities.Input = inputs
	}
	return r
}

func TestCatalogValuesOfConservativeCombination(t *testing.T) {
	// date-safe: synthetic catalog snapshot timestamp for unit tests.
	snap := Snapshot{ContractVersion: 2, DatasetVersion: "ds-test", GeneratedAt: Instant("2026-01-02T00:00:00Z")}
	cat, err := BuildCatalog(snap, ProviderReadings{
		Provider: "anthropic",
		Readings: []Reading{
			valuesTestReading("anthropic", "big", i64p(1000000), i64p(64000), []string{"low", "medium", "high"}, []string{"text", "image"}),
			valuesTestReading("anthropic", "small", i64p(200000), i64p(32000), []string{"high", "low"}, []string{"image", "text", "pdf"}),
			valuesTestReading("anthropic", "disjoint", i64p(200000), i64p(32000), []string{"xhigh"}, []string{"audio"}),
			valuesTestReading("anthropic", "none-a", i64p(200000), nil, []string{}, []string{}),
			valuesTestReading("anthropic", "none-b", i64p(200000), nil, []string{}, []string{}),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Minimum known limits + intersection in first-candidate order.
	v := cat.ValuesOf([]string{"anthropic/big", "anthropic/small"})
	if v.Window == nil || *v.Window != 200000 || v.MaxOutput == nil || *v.MaxOutput != 32000 {
		t.Fatalf("limits = (%v, %v), want (200000, 32000)", v.Window, v.MaxOutput)
	}
	if !v.LevelsKnown || !slices.Equal(v.Levels, []string{"low", "high"}) {
		t.Fatalf("levels = (%v, %v), want ([low high], true)", v.Levels, v.LevelsKnown)
	}
	if !v.InputKindsKnown || !slices.Equal(v.InputKinds, []string{"text", "image"}) {
		t.Fatalf("inputs = (%v, %v), want ([text image], true)", v.InputKinds, v.InputKindsKnown)
	}

	// Missing candidate makes all values unknown.
	if miss := cat.ValuesOf([]string{"anthropic/big", "anthropic/missing"}); miss.Window != nil || miss.MaxOutput != nil || miss.LevelsKnown || miss.InputKindsKnown {
		t.Fatalf("missing candidate yielded %+v, want all unknown", miss)
	}

	// Disjoint capability lists yield unknown (LevelsKnown=false, InputKindsKnown=false).
	dis := cat.ValuesOf([]string{"anthropic/big", "anthropic/disjoint"})
	if dis.LevelsKnown || dis.InputKindsKnown {
		t.Fatalf("disjoint capabilities yielded known: %+v", dis)
	}

	// All explicitly empty yields [] with Known=true.
	empty := cat.ValuesOf([]string{"anthropic/none-a", "anthropic/none-b"})
	if !empty.LevelsKnown || len(empty.Levels) != 0 || empty.Levels == nil {
		t.Fatalf("all-empty levels = (%#v, %v), want ([], true)", empty.Levels, empty.LevelsKnown)
	}
	if !empty.InputKindsKnown || len(empty.InputKinds) != 0 || empty.InputKinds == nil {
		t.Fatalf("all-empty inputs = (%#v, %v), want ([], true)", empty.InputKinds, empty.InputKindsKnown)
	}
}

func TestCatalogResolveEntryModel(t *testing.T) {
	// date-safe: synthetic catalog snapshot timestamp for unit tests.
	snap := Snapshot{ContractVersion: 2, DatasetVersion: "ds-test", GeneratedAt: Instant("2026-01-02T00:00:00Z")}
	devinR := valuesTestReading("devin", "swe-2-1", nil, nil, nil, nil)
	devinR.Offers = []Offer{{
		ID:       "swe-2-1",
		Position: 0,
		Entry:    &EntryLink{Provider: "devin", Model: "swe-2-1"},
		Variants: []string{"swe-2-1-high"},
	}}
	cat, err := BuildCatalog(snap, ProviderReadings{
		Provider: "devin",
		Listing:  &Listing{Basis: "api"},
		Readings: []Reading{devinR},
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := cat.ResolveEntryModel("devin", "swe-2-1-high"); got != "swe-2-1" {
		t.Fatalf("devin variant = %q, want swe-2-1", got)
	}
	if got := cat.ResolveEntryModel("devin", "devin/swe-2-1-high"); got != "swe-2-1" {
		t.Fatalf("devin prefixed variant = %q, want swe-2-1", got)
	}
	if got := cat.ResolveEntryModel("openrouter", "anthropic/claude:nitro"); got != "anthropic/claude" {
		t.Fatalf("openrouter nitro = %q, want anthropic/claude", got)
	}
	if got := cat.ResolveEntryModel("openrouter", "anthropic/claude:floor"); got != "anthropic/claude" {
		t.Fatalf("openrouter floor = %q, want anthropic/claude", got)
	}
}

func TestAccountForecastClosedJSONEmitsRequiredNulls(t *testing.T) {
	fc := AccountForecast{
		GatewayProtocol: 3,
		Account:         "a.aaaaaaaaaaaaaaaaaaaa",
		Model:           "opus",
		Answered:        []Ref{},
		Expected:        nil,
		Adds:            nil,
		BillingMode:     nil,
	}
	raw, err := json.Marshal(fc)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"gateway_protocol", "account", "model", "answered", "expected", "adds", "billing_mode"} {
		if _, ok := m[key]; !ok {
			t.Fatalf("missing required key %q in %s", key, raw)
		}
	}
	if len(m) != 7 {
		t.Fatalf("unexpected key count %d in %s", len(m), raw)
	}
}
