package savings

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/google/uuid"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/kvstore"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/usage"
)

// contractAnswers are three answers of one day as v8.1.25-pmx.2 settled them: a Claude login's answer with a known
// reference and a split cache write, a Devin answer with no known reference, and an OpenAI key's priority answer.
func contractAnswers(catalog *readings.Catalog, at time.Time) []executor.ProvimuxSettledUsage {
	answerOf := func(entry readings.Ref, whole, cached, writes int64, tier, region string) executor.ProvimuxSettledUsage {
		breakdown := usage.NewIndependentTokenBreakdown(whole-cached-writes, cached, writes, 100, 25, whole+125)
		return executor.ProvimuxSettledUsage{Catalog: catalog, Entry: entry, At: at, Day: at.Format(time.DateOnly), TZ: "UTC",
			Primary: true, Confirmed: true, Record: usage.Record{RequestID: uuid.NewString(), ResponseServiceTier: tier,
				Detail: usage.Detail{TokenBreakdown: breakdown}},
			Facts: readings.Facts{Equalities: readings.Equalities{API: new("responses"), Batch: new(false), Region: &region, CacheHint: new("30m")}},
		}
	}
	known := answerOf("claude-subscription/claude-fable-5-2", 150000, 10000, 100000, "standard", "global")
	known.Provider, known.Kind, known.Account, known.Model = "claude", "oauth", "test-opaque-account", "claude-fable-5-2"
	known.Facts.API, known.Facts.BillingMode = new("messages"), new("included")
	known.BlockTTLs = []*readings.TTL{new(readings.FiveMinutes)}
	known.Record.Detail.ReportedCacheCreationTokens = new(int64(100000))
	unknown := answerOf("devin/swe-2-1-lightning", 1000, 100, 0, "standard", "global")
	unknown.Provider, unknown.Kind, unknown.Facts.API, unknown.Model = "devin", "oauth", nil, "swe-2-1-lightning"
	plain := answerOf("openai/gpt-6.2-sol", 272001, 30000, 20000, "priority", "regional")
	plain.Provider, plain.Kind, plain.Model, plain.Host = "openai", "apikey", "gpt-6.2-sol", "api.openai.com"
	return []executor.ProvimuxSettledUsage{known, unknown, plain}
}

// asJSON is v as generic JSON, to compare answers by what they serialize to.
func asJSON(t *testing.T, v any) any {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	var out any
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Receipts saved over providers.dev contract 2 (testdata: three receipts v8.1.25-pmx.2 saved, and its answer over
// them) are read as they were, beside new receipts, which carry contract 3.
func TestSavedReceiptsOfContract2And3(t *testing.T) {
	data, err := os.ReadFile("testdata/receipts-contract-2.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		At       string            `json:"at"`
		Receipts []json.RawMessage `json:"receipts"`
		Answer   json.RawMessage   `json:"answer"`
	}
	if err := json.Unmarshal(data, &fixture); err != nil {
		t.Fatal(err)
	}
	at, err := time.Parse(time.RFC3339Nano, fixture.At)
	if err != nil {
		t.Fatal(err)
	}
	bolt, err := kvstore.OpenBoltStore(filepath.Join(t.TempDir(), "kv.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = bolt.Close() })
	save := func(data []byte) receipt {
		t.Helper()
		var rec receipt
		if err := json.Unmarshal(data, &rec); err != nil {
			t.Fatal(err)
		}
		if _, err := bolt.KVSetNX(t.Context(), receiptPrefix+rec.Day+":"+rec.ID, data, 0); err != nil {
			t.Fatal(err)
		}
		return rec
	}
	for _, data := range fixture.Receipts {
		if rec := save(data); rec.Snapshot == nil || rec.Snapshot.ContractVersion != 2 {
			t.Fatalf("fixture receipt %s is not of contract 2", rec.ID)
		}
	}
	r := newRecorder(options{useReceipts: true, now: func() time.Time { return at }, location: time.UTC, store: func() (localStore, error) { return bolt, nil }})
	r.changeScopeLocked(true, "")
	var want any
	if err := json.Unmarshal(fixture.Answer, &want); err != nil {
		t.Fatal(err)
	}
	if got := asJSON(t, receiptQuery(t, r, "all")); !reflect.DeepEqual(got, want) {
		t.Fatalf("contract 2 receipts are answered otherwise than pmx.2 answered them:\n%s", mustMarshal(t, got))
	}

	catalog, _ := receiptCatalog(t, "claude-subscription", "devin", "openai")
	for _, answer := range contractAnswers(catalog, at) {
		data, err := json.Marshal(makeReceipt(answer))
		if err != nil {
			t.Fatal(err)
		}
		if rec := save(data); rec.Snapshot == nil || rec.Snapshot.ContractVersion != 3 {
			t.Fatalf("a new receipt carries %+v, want contract 3", rec.Snapshot)
		}
	}
	both := receiptQuery(t, r, "all")
	if both.Totals.Receipts != 6 || len(both.Models) != 6 {
		t.Fatalf("contract 2 and 3 receipts together: %d receipts, %d model rows", both.Totals.Receipts, len(both.Models))
	}
	contracts := map[int]int{}
	for _, row := range asJSON(t, both.Models).([]any) {
		snapshot := row.(map[string]any)["regime"].(map[string]any)["snapshot"].(map[string]any)
		contracts[int(snapshot["contract_version"].(float64))]++
	}
	wantRows := map[string]any{}
	for _, row := range want.(map[string]any)["models"].([]any) {
		wantRows[row.(map[string]any)["row_id"].(string)] = row
	}
	for _, row := range asJSON(t, both.Models).([]any) {
		id := row.(map[string]any)["row_id"].(string)
		if old, ok := wantRows[id]; ok && !reflect.DeepEqual(row, old) {
			t.Errorf("contract 2 row %s changed beside contract 3 receipts: %v", id, row)
		}
		delete(wantRows, id)
	}
	if len(wantRows) != 0 || contracts[2] != 3 || contracts[3] != 3 {
		t.Fatalf("rows by contract %v, contract 2 rows missing %d", contracts, len(wantRows))
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	data, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
