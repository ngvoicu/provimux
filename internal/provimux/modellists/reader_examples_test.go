package modellists

// providers.dev's worked examples of its reading rules, as the test of this package's reader (summaries.go). The file
// is pinned (testdata/reading-examples.pin): the reader it belongs to and its checksum. Each example runs every part
// the Go reader answers:
//
//   - the limits, levels and kinds of input (R2, R7, R8): of a gateway's route, from the entries its accounts name; of
//     one of Pi's own routes, from the entries the example gives (R1 is not read here);
//   - the price (R4, rows 6, 7 and 10): where the values name one entry, the request names no service tier and is
//     above no size tier, and on a gateway's route one account is tried and names that entry alone (Savings prices the
//     entry an answer named; R8 over several accounts is the values' part).
//
// An example of a rule the Go reader states (R2, R7, R8 for the values, R4 for the price) that it cannot run fails the
// test, unless notRun names it with the reason; so a new example of those rules cannot pass unseen.

import (
	"bufio"
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
)

// notRun is the examples of a rule the Go reader states whose part for that rule it cannot run, and why.
var notRun = map[string]string{
	"r4-introductory-service-tier-before-list-from": "the request names a service tier: Savings reads none (savings/02-prices.md 1)",
}

type exampleAccount struct {
	Answered []string          `json:"answered"`
	Expected *string           `json:"expected"`
	Adds     map[string]string `json:"adds"`
}

type examplePrice struct {
	Input      *float64 `json:"input"`
	Output     *float64 `json:"output"`
	CacheRead  *float64 `json:"cache_read"`
	CacheWrite *float64 `json:"cache_write"`
}

type readingExample struct {
	ID    string   `json:"id"`
	Rules []string `json:"rules"`
	Route struct {
		Kind     string           `json:"kind"`
		Accounts []exampleAccount `json:"accounts"`
	} `json:"route"`
	Situation struct {
		InputTokens float64 `json:"input_tokens"`
		Lifetime    *string `json:"lifetime"`
		ServiceTier *string `json:"service_tier"`
		At          string  `json:"at"`
	} `json:"situation"`
	Values struct {
		Entries         []string     `json:"entries"`
		Billing         *string      `json:"billing"`
		PriceFrom       *string      `json:"price_from"`
		Price           examplePrice `json:"price"`
		Window          *float64     `json:"window"`
		MaxOutput       *float64     `json:"max_output"`
		ReasoningLevels []string     `json:"reasoning_levels"`
		InputKinds      []string     `json:"input_kinds"`
		FromListing     []string     `json:"from_listing"`
	} `json:"values"`
}

type readingExamples struct {
	Dataset struct {
		Summaries []json.RawMessage `json:"summaries"`
		Listings  []Listing         `json:"listings"`
	} `json:"dataset"`
	Examples []readingExample `json:"examples"`
}

// pinnedExamples reads testdata/reading-examples.json and checks it against its pin.
func pinnedExamples(t *testing.T) readingExamples {
	t.Helper()
	raw, err := os.ReadFile("testdata/reading-examples.json")
	if err != nil {
		t.Fatal(err)
	}
	pin, err := os.ReadFile("testdata/reading-examples.pin")
	if err != nil {
		t.Fatal(err)
	}
	pinned := map[string]string{}
	lines := bufio.NewScanner(bytes.NewReader(pin))
	for lines.Scan() {
		if key, value, ok := strings.Cut(lines.Text(), "="); ok && !strings.HasPrefix(key, "#") {
			pinned[key] = value
		}
	}
	sum := sha256.Sum256(raw)
	if got := hex.EncodeToString(sum[:]); pinned["sha256"] == "" || got != pinned["sha256"] {
		t.Fatalf("testdata/reading-examples.json is %s, the pin says %q: take the file again with the pin's command", got, pinned["sha256"])
	}
	if pinned["reader"] == "" {
		t.Fatal("the pin names no reader")
	}
	var examples readingExamples
	if err = json.Unmarshal(raw, &examples); err != nil {
		t.Fatal(err)
	}
	return examples
}

// gatewayRefs is R2 as the model lists apply it (handlers_provimux_values.go, provimux_model_routes_values.go): for
// each account, the entries its answers named, else the one the gateway expects; false where an account names none
// (R8: every value of the name is unknown).
func gatewayRefs(accounts []exampleAccount) ([]string, bool) {
	var refs []string
	for _, account := range accounts {
		named := slices.DeleteFunc(slices.Clone(account.Answered), func(ref string) bool { return ref == "" })
		if len(named) == 0 && account.Expected != nil && *account.Expected != "" {
			named = []string{*account.Expected}
		}
		if len(named) == 0 {
			return nil, false
		}
		refs = append(refs, named...)
	}
	return refs, true
}

// summaryTiers is every size tier a summary publishes: price_at_publication's, its next change's, and the statements'.
func summaryTiers(raw json.RawMessage) []float64 {
	type tier struct {
		Above float64 `json:"input_tokens_above"`
	}
	var summary struct {
		PriceAtPublication struct {
			Tiers      []tier `json:"tiers"`
			NextChange *struct {
				Tiers []tier `json:"tiers"`
			} `json:"next_change"`
		} `json:"price_at_publication"`
		Safe struct {
			Price struct {
				Sources []struct {
					Tiers []tier `json:"tiers"`
				} `json:"sources"`
			} `json:"price"`
		} `json:"safe"`
	}
	_ = json.Unmarshal(raw, &summary)
	all := summary.PriceAtPublication.Tiers
	if change := summary.PriceAtPublication.NextChange; change != nil {
		all = append(all, change.Tiers...)
	}
	for _, source := range summary.Safe.Price.Sources {
		all = append(all, source.Tiers...)
	}
	sizes := make([]float64, 0, len(all))
	for _, one := range all {
		sizes = append(sizes, one.Above)
	}
	return sizes
}

// askedSeconds is the lifetime the request asks for (R5), as the seconds of the option of the entry's cache.retention
// control that names it: the value the gateway adds, else the request's, else the control's default. none: no value;
// known false: a value no option names in seconds, which no field of PublishedPrice is keyed by.
func askedSeconds(raw json.RawMessage, lifetime *string, adds map[string]string) (seconds float64, none, known bool) {
	var summary struct {
		RequestControls struct {
			Items []struct {
				ID      string `json:"id"`
				Options []struct {
					Value      any            `json:"value"`
					Attributes map[string]any `json:"attributes"`
				} `json:"options"`
				Default *struct {
					Value any `json:"value"`
				} `json:"default"`
			} `json:"items"`
		} `json:"request_controls"`
	}
	_ = json.Unmarshal(raw, &summary)
	value := ""
	if added, ok := adds["cache.retention"]; ok {
		value = added
	} else if lifetime != nil {
		value = *lifetime
	}
	for _, control := range summary.RequestControls.Items {
		if control.ID != "cache.retention" {
			continue
		}
		if value == "" && control.Default != nil && control.Default.Value != nil {
			value = fmt.Sprint(control.Default.Value)
		}
		if value == "" {
			break
		}
		for _, option := range control.Options {
			if option.Value != nil && fmt.Sprint(option.Value) == value {
				s, ok := option.Attributes["retention_s"].(float64)
				return s, false, ok
			}
		}
		return 0, false, false
	}
	if value == "" {
		return 0, true, true
	}
	return 0, false, false
}

func floatText(v *float64) string {
	if v == nil {
		return "null"
	}
	return strconv.FormatFloat(*v, 'f', -1, 64)
}

func intText(v *int) string {
	if v == nil {
		return "null"
	}
	return fmt.Sprint(*v)
}

func stringText(v *string) string {
	if v == nil {
		return "null"
	}
	return *v
}

func listText(values []string, known bool) string {
	if !known {
		return "null"
	}
	return "[" + strings.Join(values, ",") + "]"
}

func TestReaderGivesTheWorkedExamples(t *testing.T) {
	examples := pinnedExamples(t)
	figures := &FiguresDocument{Summaries: map[string]json.RawMessage{}}
	for _, raw := range examples.Dataset.Summaries {
		var head struct {
			Ref string `json:"ref"`
		}
		if err := json.Unmarshal(raw, &head); err != nil || head.Ref == "" {
			t.Fatalf("a summary of the examples has no ref: %v", err)
		}
		figures.Summaries[head.Ref] = raw
	}
	listings := &Document{Listings: map[string]Listing{}}
	for _, listing := range examples.Dataset.Listings {
		listings.Listings[listing.Provider] = listing
	}

	ranValues, ranPrices, ranWrites := 0, 0, 0
	seen := map[string]bool{}
	for _, example := range examples.Examples {
		seen[example.ID] = true
		want := example.Values
		valuesRun, priceRun := false, false

		// The limits, levels and kinds of input.
		var refs []string
		named := true
		if example.Route.Kind == "provimux" {
			refs, named = gatewayRefs(example.Route.Accounts)
		} else {
			refs = want.Entries
		}
		if !named || len(refs) > 0 {
			valuesRun = true
			ranValues++
			var got ModelValues
			if named {
				got = valuesOf(refs, figures, listings)
			}
			fromListing := got.FromListing
			if fromListing == nil {
				fromListing = []string{}
			}
			wantListing := want.FromListing
			if wantListing == nil {
				wantListing = []string{}
			}
			gotText := fmt.Sprintf("window %s, max_output %s, from_listing %v, levels %s, kinds %s", intText(got.Window), intText(got.MaxOutput),
				fromListing, listText(got.Levels, got.LevelsKnown), listText(got.InputKinds, got.InputKindsKnown))
			wantText := fmt.Sprintf("window %s, max_output %s, from_listing %v, levels %s, kinds %s", floatText(want.Window), floatText(want.MaxOutput),
				wantListing, listText(want.ReasoningLevels, want.ReasoningLevels != nil), listText(want.InputKinds, want.InputKinds != nil))
			if gotText != wantText {
				t.Errorf("%s: %s, want %s", example.ID, gotText, wantText)
			}
		}

		// The price of the one entry the values name.
		priced := len(want.Entries) == 1 && example.Situation.ServiceTier == nil
		var adds map[string]string
		if priced && example.Route.Kind == "provimux" {
			one, ok := gatewayRefs(example.Route.Accounts)
			priced = ok && len(example.Route.Accounts) == 1 && len(slices.Compact(one)) == 1 && one[0] == want.Entries[0]
			if priced {
				adds = example.Route.Accounts[0].Adds
			}
		}
		if priced {
			for _, above := range summaryTiers(figures.Summary(want.Entries[0])) {
				if example.Situation.InputTokens > above {
					priced = false
				}
			}
		}
		if priced {
			priceRun = true
			ranPrices++
			at, err := time.Parse(time.RFC3339Nano, example.Situation.At)
			if err != nil {
				t.Fatalf("%s: %v", example.ID, err)
			}
			got, ok := priceOf(want.Entries[0], figures, at)
			if !ok {
				if stringText(want.Billing) != "not_applicable" || want.Price.Input != nil || want.Price.Output != nil ||
					want.Price.CacheRead != nil || want.Price.CacheWrite != nil {
					t.Errorf("%s: no price, want %+v (billing %s)", example.ID, want.Price, stringText(want.Billing))
				}
			} else {
				gotText := fmt.Sprintf("billing %s, price_from %s, input %s, output %s, cache_read %s", got.Billing, stringText(got.PriceFrom),
					floatText(got.Input), floatText(got.Output), floatText(got.CacheRead))
				wantText := fmt.Sprintf("billing %s, price_from %s, input %s, output %s, cache_read %s", stringText(want.Billing),
					stringText(want.PriceFrom), floatText(want.Price.Input), floatText(want.Price.Output), floatText(want.Price.CacheRead))
				if gotText != wantText {
					t.Errorf("%s: %s, want %s", example.ID, gotText, wantText)
				}
				// The cache write of the lifetime asked, where a field of the price is keyed by it.
				seconds, none, known := askedSeconds(figures.Summary(want.Entries[0]), example.Situation.Lifetime, adds)
				write, keyed := (*float64)(nil), known
				switch {
				case !known:
				case none:
					write = got.CacheWrite
				case seconds == 300:
					write = got.CacheWrite5m
				case seconds == 1800:
					write = got.CacheWrite30m
				case seconds == 3600:
					write = got.CacheWrite1h
				case seconds == 43200:
					write = got.CacheWrite12h
				default:
					keyed = false
				}
				if keyed {
					ranWrites++
					if floatText(write) != floatText(want.Price.CacheWrite) {
						t.Errorf("%s: cache_write %s, want %s", example.ID, floatText(write), floatText(want.Price.CacheWrite))
					}
				}
			}
		}

		reason, listed := notRun[example.ID]
		missed := false
		for _, rule := range example.Rules {
			switch rule {
			case "R2", "R7", "R8":
				missed = missed || !valuesRun
			case "R4":
				missed = missed || !priceRun
			}
		}
		switch {
		case missed && !listed:
			t.Errorf("%s (%v): a rule the Go reader states, not run", example.ID, example.Rules)
		case !missed && listed:
			t.Errorf("%s: runs now; take it out of notRun (%s)", example.ID, reason)
		}
	}
	for id := range notRun {
		if !seen[id] {
			t.Errorf("notRun names %s, which the examples do not have", id)
		}
	}
	t.Logf("%d worked examples: the values of %d, the price of %d (the cache write of %d), %d not run by reason",
		len(examples.Examples), ranValues, ranPrices, ranWrites, len(notRun))
}
