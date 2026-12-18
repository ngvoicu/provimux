package cliproxy

import (
	"bytes"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
)

// The registry's gap fill on the v3 readings changes no model: testdata/provimux-registry holds one dataset's v3
// shards of the listing providers, the catalog sections of v8.1.25-pmx.2 (the fields the gap fill reads), and
// golden.json, what v8.1.25-pmx.2 registered from the same dataset's v2 shards: every catalog model through the
// registry's overlay, every learned model (a reading of a section with a live list that the catalog lacks) through
// the composition, its name, window, output limit and modalities, and whether providers.dev filled any of them.
// One exception: google-ai-ultra.json holds the readings of dataset 3fb63aaa20e1a1ff (Google's plan page, no limits),
// byte for byte, under the meta of the others, since a round takes one dataset. Its four models are in the catalog,
// which the gap fill leaves unfilled either way.
const provimuxRegistryTestdata = "testdata/provimux-registry"

type provimuxRegistryRow struct {
	Filled bool     `json:"filled"`
	Name   string   `json:"name"`
	Window int      `json:"window"`
	Output int      `json:"output"`
	In     []string `json:"in"`
	Out    []string `json:"out"`
}

func provimuxRegistryRowOf(model *ModelInfo, filled bool) provimuxRegistryRow {
	return provimuxRegistryRow{filled, model.DisplayName, provimuxWindowOf(model), provimuxOutputOf(model),
		model.SupportedInputModalities, model.SupportedOutputModalities}
}

func provimuxReadTestJSON(t *testing.T, name string, into any) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(provimuxRegistryTestdata, name))
	if err != nil {
		t.Fatal(err)
	}
	if into != nil {
		if err := json.Unmarshal(data, into); err != nil {
			t.Fatalf("%s: %v", name, err)
		}
	}
	return data
}

// provimuxRegistryCatalog is the readings catalog a gateway holds after a round over the pinned v3 shards.
func provimuxRegistryCatalog(t *testing.T) *readings.Catalog {
	t.Helper()
	files, err := os.ReadDir(filepath.Join(provimuxRegistryTestdata, "readings"))
	if err != nil {
		t.Fatal(err)
	}
	var providers []string // the listing providers of the sections: one shard each
	for _, file := range files {
		providers = append(providers, strings.TrimSuffix(file.Name(), ".json"))
	}
	shards := map[string][]byte{}
	var snapshot readings.Snapshot
	for _, provider := range providers {
		var shard readings.One[json.RawMessage]
		shards["/api/v3/readings/"+provider] = provimuxReadTestJSON(t, filepath.Join("readings", provider+".json"), &shard)
		snapshot = shard.Meta
	}
	meta, err := json.Marshal(readings.Meta{Snapshot: snapshot, Directory: readings.Directory{Providers: providers, PIRoutes: []readings.PIWay{}}})
	if err != nil {
		t.Fatal(err)
	}
	shards["/api/v3/meta"] = meta
	generated, err := time.Parse(time.RFC3339Nano, string(snapshot.GeneratedAt))
	if err != nil {
		t.Fatal(err)
	}
	client, err := readings.NewClient(readings.Options{
		Providers: providers,
		Now:       func() time.Time { return generated.Add(time.Minute) },
		Transport: reviewRT(func(req *http.Request) (*http.Response, error) {
			body, ok := shards[req.URL.Path]
			if !ok {
				return &http.Response{Request: req, StatusCode: http.StatusNotFound, Body: io.NopCloser(bytes.NewReader(nil))}, nil
			}
			return &http.Response{Request: req, StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(bytes.NewReader(body))}, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := client.Refresh(t.Context()); err != nil {
		t.Fatalf("a round over the pinned shards: %v", err)
	}
	return client.Held()
}

func TestProvimuxRegistryGapFillUnchangedOnV3(t *testing.T) {
	provimuxPublishedReset(t)
	catalog := provimuxRegistryCatalog(t)
	provimuxActiveReadings.set(nil, true, catalog, false, time.Time{}, nil)

	var sections map[string][]*ModelInfo
	provimuxReadTestJSON(t, "catalog.json", &sections)
	got := map[string]provimuxRegistryRow{}
	inCatalog := map[string]map[string]bool{}
	for key, models := range sections {
		section := key
		if strings.HasPrefix(key, "codex-") {
			section = "codex"
		}
		provider := modellists.ListingProvider(section)
		if inCatalog[section] == nil {
			inCatalog[section] = map[string]bool{}
		}
		for _, raw := range models {
			inCatalog[section][provimuxPublishedKey(provider, raw.ID)] = true
			seen := provimuxCatalogOverlayOf(section, raw)
			filled := seen != nil
			if !filled {
				seen = raw
			}
			got["catalog "+key+" "+raw.ID] = provimuxRegistryRowOf(seen, filled)
		}
	}
	for _, section := range provimuxAllSections() {
		if section == "vertex" || section == "aistudio" {
			continue // no live list: nothing is learned
		}
		provider := modellists.ListingProvider(section)
		held, _ := catalog.Readings(provider)
		for _, reading := range held {
			if inCatalog[section][provimuxPublishedKey(provider, reading.Model)] {
				continue
			}
			live := &ModelInfo{ID: reading.Model, Object: "model", Type: section}
			learned := provimuxRegistryRowOf(provimuxComposeLearned(section, live), false)
			learned.Filled = !reflect.DeepEqual(learned, provimuxRegistryRowOf(live, false))
			got["learned "+section+" "+reading.Model] = learned
		}
	}

	var want map[string]provimuxRegistryRow
	provimuxReadTestJSON(t, "golden.json", &want)
	keys := make([]string, 0, len(want)+len(got))
	for key := range want {
		keys = append(keys, key)
	}
	for key := range got {
		if _, ok := want[key]; !ok {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	counts := map[string]int{}
	for _, key := range keys {
		g, inGot := got[key]
		w, inWant := want[key]
		switch {
		case !inWant:
			t.Errorf("%s: a model pmx.2 did not register: %+v", key, g)
		case !inGot:
			t.Errorf("%s: no longer registered, pmx.2 had %+v", key, w)
		case !reflect.DeepEqual(g, w):
			t.Errorf("%s: %+v, pmx.2 %+v", key, g, w)
		default:
			counts["unchanged"]++
		}
		kind, _, _ := strings.Cut(key, " ")
		counts[kind]++
		if g.Filled {
			counts[kind+" filled"]++
		}
	}
	if counts["catalog"] != 288 || counts["learned"] != 69 || counts["catalog filled"] != 4 || counts["learned filled"] != 69 {
		t.Errorf("unexpected inventory: %v", counts)
	}
	t.Logf("%d catalog models (%d filled), %d learned models (%d filled), %d registry changes against pmx.2",
		counts["catalog"], counts["catalog filled"], counts["learned"], counts["learned filled"], len(keys)-counts["unchanged"])
}
