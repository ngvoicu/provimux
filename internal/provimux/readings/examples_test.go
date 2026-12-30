package readings

import (
	"crypto/sha256"
	_ "embed"
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/MoeForge/moego/json"
)

//go:embed testdata/examples.json
var exampleJSON []byte

type route struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

type vector struct {
	ID           string                     `json:"id"`
	Route        route                      `json:"route"`
	Facts        Facts                      `json:"facts"`
	Expected     map[string]json.RawMessage `json:"expect"`
	Snapshot     json.RawMessage            `json:"snapshot"`
	SnapshotCase string                     `json:"snapshot_case"`
	Client       string                     `json:"client"`
	Body         json.RawMessage            `json:"body"`
	Block        json.RawMessage            `json:"block"`
	Forecast     *struct {
		Adds *Additions `json:"adds"`
	} `json:"forecast"`
	ForecastBlock *ForecastBlock   `json:"forecast_block"`
	Answer        *AttemptKey      `json:"answer"`
	Observed      *AnsweredAttempt `json:"observed_attempt"`
	Observation   *struct {
		Body       json.RawMessage `json:"body"`
		Status     string          `json:"status"`
		Overage    string          `json:"overage"`
		Attributed bool            `json:"credential_attributed"`
	} `json:"observation"`
	Total *int64 `json:"total"`
}

// The shared conformance oracle: providers.dev's /api/v3/examples.json, pinned by its SHA-256.
const examplesDigest = "421077f1fc4548da8c169857d9f478fbdd79cdb429440316e15ad4b3774631c8"

type examples struct {
	Meta
	Providers []json.RawMessage `json:"providers"`
	Cases     []vector          `json:"cases"`
}

// exampleCatalog decodes the pinned fixture and loads each of its providers as the client loads a shard.
func exampleCatalog(t *testing.T) (examples, *Catalog) {
	t.Helper()
	if got := fmt.Sprintf("%x", sha256.Sum256(exampleJSON)); got != examplesDigest {
		t.Fatalf("fixture SHA-256 = %s, want %s", got, examplesDigest)
	}
	var fixture examples
	if err := json.Unmarshal(exampleJSON, &fixture); err != nil {
		t.Fatal(err)
	}
	if fixture.ContractVersion != 3 || len(fixture.Cases) != 217 || len(fixture.Providers) != 40 ||
		len(fixture.Directory.Providers) != len(fixture.Providers) {
		t.Fatal("unexpected fixture inventory")
	}
	catalog := newCatalog(fixture.Snapshot)
	for i, raw := range fixture.Providers {
		id := fixture.Directory.Providers[i]
		envelope := mustJSON(t, One[json.RawMessage]{Meta: fixture.Snapshot, Data: raw})
		if err := addAsset(catalog, id, envelope); err != nil {
			t.Fatalf("fixture provider %s: %v", id, err)
		}
	}
	return fixture, catalog
}

func TestExamples(t *testing.T) {
	fixture, catalog := exampleCatalog(t)
	alternates := map[string]*Catalog{}
	ids := map[string]bool{}
	for _, c := range fixture.Cases {
		if ids[c.ID] {
			t.Fatalf("duplicate fixture case %s", c.ID)
		}
		ids[c.ID] = true
		if len(c.Snapshot) > 0 {
			var header struct {
				Meta Snapshot `json:"meta"`
			}
			if err := json.Unmarshal(c.Snapshot, &header); err != nil {
				t.Fatal(err)
			}
			alternate := newCatalog(header.Meta)
			if err := addAsset(alternate, c.Route.Provider, c.Snapshot); err != nil {
				t.Fatalf("alternate %s: %v", c.ID, err)
			}
			alternates[c.ID] = alternate
		}
	}
	// The gateway does not read a reading's request block, so it projects no registration.request: an expected one
	// is counted, not compared. Its case still looks up and evaluates its route.
	var cases, fields, expectedFields, unprojected int
	for _, c := range fixture.Cases {
		expectedFields += len(c.Expected)
		if t.Run(c.ID, func(t *testing.T) {
			active := catalog
			if len(c.Snapshot) > 0 {
				active = alternates[c.ID]
			} else if c.SnapshotCase != "" {
				active = alternates[c.SnapshotCase]
			}
			reading, ok := active.Lookup(Ref(c.Route.Provider + "/" + c.Route.Model))
			if !ok {
				t.Fatal("missing fixture route")
			}
			actual := evaluateVector(t, c, reading, active.snapshot.GeneratedAt)
			for key, raw := range c.Expected {
				var expected any
				if err := json.Unmarshal(raw, &expected); err != nil {
					t.Fatal(err)
				}
				if registration, ok := expected.(map[string]any); ok && key == "registration" {
					if _, stated := registration["request"]; stated {
						delete(registration, "request")
						unprojected++
						if len(registration) == 0 {
							continue
						}
					}
				}
				if got, exists := actual[key]; !exists || !matchesExample(got, expected) {
					t.Errorf("%s = %s, want %s", key, mustJSON(t, got), raw)
				} else {
					fields++
				}
			}
		}) {
			cases++
		}
	}
	t.Logf("%d/%d cases, %d/%d expected fields, %d request blocks not projected",
		cases, len(fixture.Cases), fields, expectedFields, unprojected)
	if cases != 217 || fields != 541 || expectedFields != 546 || unprojected != 5 {
		t.Fail()
	}
}

// TestExamplesRequestBlocks loads the pinned readings that carry a request block, which the gateway does not read:
// each decodes and looks up like any other reading.
func TestExamplesRequestBlocks(t *testing.T) {
	fixture, catalog := exampleCatalog(t)
	var blocks int
	for i, raw := range fixture.Providers {
		var wire struct {
			Readings []struct {
				Model   string          `json:"model"`
				Request json.RawMessage `json:"request"`
			} `json:"readings"`
		}
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		for _, r := range wire.Readings {
			if len(r.Request) == 0 {
				continue
			}
			blocks++
			ref := Ref(fixture.Directory.Providers[i] + "/" + r.Model)
			if reading, ok := catalog.Lookup(ref); !ok || reading.Model != r.Model {
				t.Errorf("%s: a reading with a request block does not look up", ref)
			}
		}
	}
	if blocks != 74 {
		t.Fatalf("%d readings with a request block, want 74", blocks)
	}
}

// TestExamplesDecodedFields decodes the pinned readings' single safe limits with their dates and the measured
// lower bounds of input windows (at_least), their service tiers and their profiles' pre-summed cache checks.
func TestExamplesDecodedFields(t *testing.T) {
	fixture, catalog := exampleCatalog(t)
	var windows, outputs, dated, atLeast, tiered, checked int
	for _, provider := range fixture.Directory.Providers {
		readings, _ := catalog.Readings(provider)
		for _, r := range readings {
			if len(r.ServiceTiers) > 0 {
				tiered++
			}
			for _, profile := range r.Cache.Profiles {
				if profile.Checks != nil {
					checked++
				}
			}
			for _, limit := range []*Limit{r.Limits.InputWindow, r.Limits.MaxOutput} {
				if limit == nil {
					continue
				}
				if limit.Date != nil {
					dated++
				}
				if limit.AtLeast {
					atLeast++
					if limit != r.Limits.InputWindow || limit.Source != "measured" {
						t.Fatalf("%s/%s: at_least on a limit other than a measured input window", provider, r.Model)
					}
				}
			}
			if r.Limits.InputWindow != nil {
				windows++
			}
			if r.Limits.MaxOutput != nil {
				outputs++
			}
		}
	}
	if windows != 1660 || outputs != 1526 || dated != windows+outputs || atLeast != 22 || tiered != 127 || checked != 55 {
		t.Fatalf("%d input windows, %d max outputs, %d dated, %d at_least; %d tiered readings, %d checked profiles",
			windows, outputs, dated, atLeast, tiered, checked)
	}
}

// TestExamplesCacheShorthands reads the decoded readings of the pinned fixture, not an evaluation of them: an
// explicit null retention default stays unstated (never the short profile), and support "no" and a bare
// support "yes" expand to their whole form.
func TestExamplesCacheShorthands(t *testing.T) {
	fixture, catalog := exampleCatalog(t)
	shorthands := map[string][]Ref{}
	for i, raw := range fixture.Providers {
		var wire struct {
			Readings []struct {
				Model string         `json:"model"`
				Cache map[string]any `json:"cache"`
			} `json:"readings"`
		}
		if err := json.Unmarshal(raw, &wire); err != nil {
			t.Fatal(err)
		}
		for _, r := range wire.Readings {
			ref := Ref(fixture.Directory.Providers[i] + "/" + r.Model)
			retention, _ := r.Cache["retention"].(map[string]any)
			switch _, stated := retention["default"]; {
			case len(r.Cache) == 1 && r.Cache["support"] == "no":
				shorthands["no"] = append(shorthands["no"], ref)
			case len(r.Cache) == 1 && r.Cache["support"] == "yes":
				shorthands["yes"] = append(shorthands["yes"], ref)
			case stated:
				shorthands["null"] = append(shorthands["null"], ref)
			case retention != nil:
				shorthands["default"] = append(shorthands["default"], ref)
			}
		}
	}
	if len(shorthands["no"]) != 54 || len(shorthands["yes"]) != 452 || len(shorthands["default"]) != 74 ||
		!reflect.DeepEqual(shorthands["null"], []Ref{
			"aimlapi/anthropic/claude-haiku-5.5", "aimlapi/anthropic/claude-opus-5.5", "aimlapi/anthropic/claude-sonnet-5.5",
			"alibaba/qwen4-35b-a3b", "alibaba/qwen4-max", "alibaba-cn/qwen4-max",
		}) {
		t.Fatalf("unexpected shorthand inventory: %d no, %d yes, %d stated default, null %v",
			len(shorthands["no"]), len(shorthands["yes"]), len(shorthands["default"]), shorthands["null"])
	}
	reading := func(ref Ref) *Reading {
		r, ok := catalog.Lookup(ref)
		if !ok {
			t.Fatalf("missing %s", ref)
		}
		return r
	}
	for _, ref := range shorthands["null"] {
		c := reading(ref).Cache
		if c.Support != "yes" || c.ShortProfile == nil || c.Retention == nil || !c.Retention.UnstatedDefault ||
			len(c.Retention.Options) == 0 {
			t.Errorf("%s: retention default is not an unstated null: %s", ref, mustJSON(t, c))
		}
	}
	for _, ref := range shorthands["default"] {
		if c := reading(ref).Cache; c.Retention == nil || c.Retention.UnstatedDefault {
			t.Errorf("%s: an omitted retention default reads as unstated", ref)
		}
	}
	none := Profile{RetentionS: new(int64(0)), RelyOnS: new(int64(0))}
	for _, ref := range shorthands["no"] {
		want := Cache{Support: "no", ShortProfile: new("short"), LongProfile: new("long"),
			Profiles: map[string]Profile{"short": none, "long": none}}
		if c := reading(ref).Cache; !reflect.DeepEqual(c, want) {
			t.Errorf("%s: support no = %s", ref, mustJSON(t, c))
		}
	}
	for _, ref := range shorthands["yes"] {
		want := Cache{Support: "yes", ShortProfile: new("implicit"), Profiles: map[string]Profile{"implicit": {}},
			Regimes: CacheTable{{Value: new("implicit")}}}
		if c := reading(ref).Cache; !reflect.DeepEqual(c, want) {
			t.Errorf("%s: bare support yes = %s", ref, mustJSON(t, c))
		}
	}
}

func evaluateVector(t *testing.T, c vector, reading *Reading, generation Instant) map[string]any {
	t.Helper()
	facts := c.Facts
	if len(c.Body) > 0 {
		facts = ObserveCacheBody(reading, facts, c.Body, c.Block)
		if !reflect.DeepEqual(facts, c.Facts) {
			t.Errorf("wire facts = %s, want %s", mustJSON(t, facts), mustJSON(t, c.Facts))
		}
	}
	if c.Observed != nil && c.Observation != nil && c.Answer != nil {
		observation := c.Observation
		receipt := *c.Observed
		receipt.GatewayProtocol = 3
		receipt.BlockTTLs = CaptureBlockTTLs(observation.Body)
		receipt.BillingMode = ClaudeBillingMode(observation.Status, observation.Overage, observation.Attributed)
		return object(t, SettleClaudeWrite(reading, facts, generation, *c.Answer, receipt, c.Total))
	}
	var unknownRewrite bool
	if c.Forecast != nil && c.ForecastBlock != nil {
		var hint *string
		hint, unknownRewrite = ForecastClaudeBlock(c.Forecast.Adds, *c.ForecastBlock)
		if !unknownRewrite {
			if !reflect.DeepEqual(hint, facts.CacheHint) {
				t.Errorf("forecast hint = %s, want %s", mustJSON(t, hint), mustJSON(t, facts.CacheHint))
			}
			facts.CacheHint = hint
		}
	}
	result := Evaluate(reading, facts, generation, c.Client, unknownRewrite)
	actual := object(t, result)
	for i, name := range []string{"input", "output", "cache_read", "cache_write"} {
		actual[name] = actual["price"].([]any)[i]
	}
	actual["reference_ref"] = nil
	if result.Reference != nil && result.Reference.Ref != nil {
		actual["reference_ref"] = string(*result.Reference.Ref)
	}
	return actual
}

func matchesExample(actual, expected any) bool {
	switch expected := expected.(type) {
	case map[string]any:
		object, ok := actual.(map[string]any)
		if !ok {
			return false
		}
		for key, value := range expected {
			if got, exists := object[key]; !exists || !matchesExample(got, value) {
				return false
			}
		}
		return true
	case []any:
		list, ok := actual.([]any)
		if !ok || len(list) != len(expected) {
			return false
		}
		for i, value := range expected {
			if !matchesExample(list[i], value) {
				return false
			}
		}
		return true
	default:
		return reflect.DeepEqual(actual, expected)
	}
}

func mustJSON(t *testing.T, value any) json.RawMessage {
	t.Helper()
	body, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return body
}

func object(t *testing.T, value any) map[string]any {
	t.Helper()
	var result map[string]any
	if err := json.Unmarshal(mustJSON(t, value), &result); err != nil {
		t.Fatal(err)
	}
	return result
}

func TestAssetCap(t *testing.T) {
	if _, err := readBounded(strings.NewReader(strings.Repeat("x", maxAssetBytes+1)), maxAssetBytes); err == nil {
		t.Fatal("oversized asset accepted")
	}
	if path := os.Getenv("READINGS_PINNED_PUBLICATION"); path != "" {
		t.Run("pinned-publication", func(t *testing.T) { verifyPublication(t, path) })
	}
}

func verifyPublication(t *testing.T, path string) {
	t.Helper()
	metaBody, err := os.ReadFile(path + "/meta.json")
	if err != nil {
		t.Fatal(err)
	}
	var snapshot Snapshot
	if err := json.Unmarshal(metaBody, &snapshot); err != nil {
		t.Fatal(err)
	}
	clock, _ := snapshot.GeneratedAt.calendar()
	meta, err := decodeMeta(metaBody, clock)
	if err != nil {
		t.Fatal(err)
	}
	catalog := newCatalog(meta.Snapshot)
	if meta.DatasetVersion != "96a2acdff9a69a27" || len(meta.Directory.Providers) != 340 {
		t.Fatalf("unexpected production publication %s (%d shards)", meta.DatasetVersion, len(meta.Directory.Providers))
	}
	var biggest int
	var provider string
	for _, id := range meta.Directory.Providers {
		body, err := os.ReadFile(path + "/readings/" + id + ".json")
		if err != nil {
			t.Fatal(err)
		}
		if err := addAsset(catalog, id, body); err != nil {
			t.Fatal(err)
		}
		if len(body) > biggest {
			biggest, provider = len(body), id
		}
	}
	t.Logf("dataset %s: %d shards, largest %s %d bytes, cap %d bytes",
		meta.DatasetVersion, len(meta.Directory.Providers), provider, biggest, maxAssetBytes)
}
