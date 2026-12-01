package modellists

import (
	"slices"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
)

// summariesDoc holds the given summaries, as a fetch would, keyed by their ref.
func summariesDoc(t *testing.T, summaries ...map[string]any) *FiguresDocument {
	t.Helper()
	doc := &FiguresDocument{Summaries: map[string]json.RawMessage{}}
	for _, summary := range summaries {
		raw, err := json.Marshal(summary)
		if err != nil {
			t.Fatal(err)
		}
		doc.Summaries[summary["ref"].(string)] = raw
	}
	return doc
}

func summaryWith(ref string, window, output any) map[string]any {
	return map[string]any{"ref": ref, "safe": map[string]any{
		"input_window": map[string]any{"value": window}, "max_output": map[string]any{"value": output}}}
}

func intPtrOf(v int) *int { return &v }

func valueText(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}

// Rows 12, 13, 19 and 20: a named entry's safe values; a null one from its listing row (R7, max_input before
// context_window); several entries by R8 (the smallest limit, unknown where one states none; levels and kinds of input
// only where all agree); a ref with no summary gives only its listing row's limits and is no entry.
func TestValuesOfTheNamedEntries(t *testing.T) {
	figures := summariesDoc(t,
		summaryWith("claude-subscription/opus", 1000000, 128000),
		summaryWith("anthropic/opus", 800000, nil),
		summaryWith("openai-codex/sol", nil, nil),
	)
	supported, unsupported := true, false
	listings := &Document{Listings: map[string]Listing{
		"anthropic": {Provider: "anthropic", Models: []ListingModel{{ID: "opus", Entry: &ListingEntry{Provider: "anthropic", Model: "opus"},
			MaxOutput: intPtrOf(64000), InputModalities: []string{"text", "image"}, Reasoning: &Reasoning{Supported: &supported, Levels: []string{"low", "high"}}}}},
		"claude-subscription": {Provider: "claude-subscription", Models: []ListingModel{{ID: "opus",
			InputModalities: []string{"text", "image"}, Reasoning: &Reasoning{Levels: []string{"low", "high"}}}}},
		"openai-codex": {Provider: "openai-codex", Models: []ListingModel{{ID: "sol", ContextWindow: intPtrOf(400000), MaxInput: intPtrOf(272000),
			Reasoning: &Reasoning{Supported: &unsupported, Levels: []string{"x"}}}}},
		"devin": {Provider: "devin", Models: []ListingModel{{ID: "unpublished", ContextWindow: intPtrOf(100000)}}},
	}}
	for _, tc := range []struct {
		name            string
		refs            []string
		window, output  any
		listed          []string
		levels          []string
		levelsKnown     bool
		entries         []string
		inputKindsKnown bool
	}{
		{"one entry, all safe", []string{"claude-subscription/opus"}, 1000000, 128000, nil, []string{"low", "high"}, true, []string{"claude-subscription/opus"}, true},
		{"R7: the output from the listing", []string{"anthropic/opus"}, 800000, 64000, []string{"max_output"}, []string{"low", "high"}, true, []string{"anthropic/opus"}, true},
		{"R7: max_input is the window; not supported is no levels", []string{"openai-codex/sol"}, 272000, nil, []string{"window"}, []string{}, true, []string{"openai-codex/sol"}, false},
		{"R8: the smallest of two", []string{"claude-subscription/opus", "anthropic/opus"}, 800000, 64000, []string{"max_output"}, []string{"low", "high"}, true,
			[]string{"claude-subscription/opus", "anthropic/opus"}, true},
		{"R8: unknown where one states none", []string{"anthropic/opus", "openai-codex/sol"}, 272000, nil, []string{"max_output", "window"}, nil, false,
			[]string{"anthropic/opus", "openai-codex/sol"}, false},
		{"a ref with no summary", []string{"devin/unpublished"}, 100000, nil, []string{"window"}, nil, false, nil, false},
		{"no ref", nil, nil, nil, nil, nil, false, nil, false},
		{"a ref nothing has", []string{"xai/none"}, nil, nil, nil, nil, false, nil, false},
	} {
		got := valuesOf(tc.refs, figures, listings)
		if valueText(got.Window) != tc.window || valueText(got.MaxOutput) != tc.output || !slices.Equal(got.FromListing, tc.listed) ||
			got.LevelsKnown != tc.levelsKnown || !slices.Equal(got.Levels, tc.levels) || !slices.Equal(got.Entries, tc.entries) ||
			got.InputKindsKnown != tc.inputKindsKnown {
			t.Errorf("%s: %+v (window %v, output %v)", tc.name, got, valueText(got.Window), valueText(got.MaxOutput))
		}
	}
}

// Rows 6, 7 and 10: the price in effect as published, the dated change at its instant (R4), the cache writes by
// lifetime (R5), and no price for a billing of not_applicable.
func TestPriceOfAnEntry(t *testing.T) {
	usd := func(meter string, amount float64, lifetime any) map[string]any {
		return map[string]any{"meter": meter, "lifetime_s": lifetime, "lifetime_value": nil, "amount": amount, "currency": "USD",
			"unit": map[string]any{"name": "token", "quantity": 1000000}}
	}
	figures := summariesDoc(t,
		map[string]any{"ref": "anthropic/opus", "pricing": map[string]any{"billing": "per_use"}, "price_from": nil,
			"price_at_publication": map[string]any{"rates": []any{usd("text.input", 4, nil), usd("text.output", 20, nil), usd("text.cache_read", 0.4, nil),
				usd("text.cache_write", 5, 300), usd("text.cache_write", 8, 3600),
				map[string]any{"meter": "web_search", "amount": 10, "currency": "USD", "unit": map[string]any{"name": "search", "quantity": 1000}}},
				// date-safe: a dated change inside a summary; the test reads it at instants it sets.
				"next_change": map[string]any{"at": "2027-03-01T00:00:00Z", "rates": []any{usd("text.input", 6, nil), usd("text.output", 30, nil)}}}},
		map[string]any{"ref": "claude-subscription/opus", "pricing": map[string]any{"billing": "reference"}, "price_from": "anthropic/opus",
			"price_at_publication": map[string]any{"rates": []any{usd("text.input", 4, nil), usd("text.output", 20, nil), usd("text.cache_write", 5, nil)}}},
		map[string]any{"ref": "kimi/plan", "pricing": map[string]any{"billing": "not_applicable"},
			"price_at_publication": map[string]any{"rates": []any{usd("text.input", 1, nil), usd("text.output", 2, nil)}}},
	)
	// date-safe: instants on either side of the summary's dated change.
	before, after := time.Date(2027, 2, 28, 0, 0, 0, 0, time.UTC), time.Date(2027, 3, 1, 0, 0, 0, 0, time.UTC)
	price, ok := priceOf("anthropic/opus", figures, before)
	if !ok || *price.Input != 4 || *price.Output != 20 || *price.CacheRead != 0.4 || *price.CacheWrite != 5 || *price.CacheWrite1h != 8 || price.Billing != "per_use" {
		t.Fatalf("in effect: %+v", price)
	}
	if price, ok = priceOf("anthropic/opus", figures, after); !ok || *price.Input != 6 || price.CacheRead != nil || price.CacheWrite != nil {
		t.Fatalf("after the dated change: %+v", price)
	}
	if price, ok = priceOf("claude-subscription/opus", figures, before); !ok || price.Billing != "reference" || *price.PriceFrom != "anthropic/opus" ||
		*price.CacheWrite != 5 || *price.CacheWrite1h != 5 {
		t.Fatalf("a reference price, a write rate keyed by no lifetime: %+v", price)
	}
	for _, ref := range []string{"kimi/plan", "xai/none"} {
		if _, ok = priceOf(ref, figures, before); ok {
			t.Fatalf("%s: priced", ref)
		}
	}
}

// Row 3: the entry of a model id is the one its listing row names, by id, alias or variant, exactly.
func TestListedEntryOf(t *testing.T) {
	held := &Document{Listings: map[string]Listing{"devin": {Provider: "devin", Models: []ListingModel{
		{ID: "swe-2-1", Entry: &ListingEntry{Provider: "devin", Model: "swe-2-1"}, Aliases: []string{"swe-latest"}, Variants: []string{"swe-2-1-high"}},
		{ID: "no-entry"},
	}}}}
	SetListingsHeld(func() *Document { return held })
	t.Cleanup(func() { SetListingsHeld(nil) })
	for id, want := range map[string]string{"swe-2-1": "devin/swe-2-1", "swe-latest": "devin/swe-2-1", "swe-2-1-high": "devin/swe-2-1",
		"SWE-2-1": "", "no-entry": "", "swe-2-1-max": ""} {
		if got := ListedEntryOf("devin", id); got != want {
			t.Errorf("%s: %q, want %q", id, got, want)
		}
	}
	SetListingsHeld(nil)
	if got := ListedEntryOf("devin", "swe-2-1"); got != "" {
		t.Fatalf("no listing held: %q", got)
	}
}

// The providers Provimux asks for are exactly those the map can name: every row's provider is among them, and each of
// them is some row's.
func TestEntryProvidersAreTheMapsRows(t *testing.T) {
	named := map[string]bool{}
	for _, host := range []string{"api.anthropic.com", "chatgpt.com", "api.openai.com", "api.githubcopilot.com", "cloudcode-pa.googleapis.com",
		"server.codeium.com", "api.meta.ai", "api.x.ai", "generativelanguage.googleapis.com", "aiplatform.googleapis.com"} {
		for _, provider := range []string{"claude", "codex", "copilot", "antigravity", "devin", "meta", "xai", "gemini", "vertex"} {
			for _, kind := range []string{"oauth", "apikey"} {
				for _, signer := range []string{SignerAPIKey, SignerAuthorization} {
					if entry := EntryProvider(provider, kind, host, signer); entry != "" {
						named[entry] = true
					}
				}
			}
		}
	}
	for host := range entryHostProviders {
		named[EntryProvider("openai-compatibility", "apikey", host, "")] = true
	}
	var rows []string
	for provider := range named {
		rows = append(rows, provider)
	}
	slices.Sort(rows)
	if !slices.Equal(rows, EntryProviders()) {
		t.Fatalf("the map names %v, the request asks for %v", rows, EntryProviders())
	}
}
