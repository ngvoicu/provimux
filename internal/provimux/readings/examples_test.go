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

type vector struct {
	ID           string                     `json:"id"`
	Route        EntryLink                  `json:"route"`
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

func TestExamples(t *testing.T) {
	const digest = "1dd9f9abdd5982848c42a9da0c39e0ea74bf5631688770bef1063aafdfc4c4a1"
	if got := fmt.Sprintf("%x", sha256.Sum256(exampleJSON)); got != digest {
		t.Fatalf("fixture SHA-256 = %s, want %s", got, digest)
	}
	var fixture struct {
		Meta
		Providers []json.RawMessage `json:"providers"`
		Cases     []vector          `json:"cases"`
	}
	if err := json.Unmarshal(exampleJSON, &fixture); err != nil {
		t.Fatal(err)
	}
	if len(fixture.Cases) != 346 || len(fixture.Providers) != 45 ||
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
	var cases, fields, expectedFields int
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
	t.Logf("%d/%d cases, %d/%d expected fields", cases, len(fixture.Cases), fields, expectedFields)
	if cases != 346 || fields != 585 || expectedFields != 585 {
		t.Fail()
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
	if meta.DatasetVersion != "9f4c2363eb5bd5b7" || len(meta.Directory.Providers) != 336 {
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
