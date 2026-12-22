package registry

import (
	"fmt"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/virtualmodels"
	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

// Tests of models.only-virtual-models at the registry (only-virtual-models.md 16 to 18): putting a rule in force,
// the list gate (G1), the resolution of auto under a rule, and the status's reading. The rule itself is tested in
// internal/provimux/virtualmodels; the service-level cases are in sdk/cliproxy.

func virtualModelsReset(t *testing.T) {
	t.Helper()
	ResetProvimuxVirtualModels()
	t.Cleanup(ResetProvimuxVirtualModels)
}

// virtualModelsRegister registers models as an account does: the rule is never consulted.
func virtualModelsRegister(t *testing.T, clientID string, models []*ModelInfo) {
	t.Helper()
	GetGlobalRegistry().RegisterClient(clientID, "test", models)
	t.Cleanup(func() { GetGlobalRegistry().UnregisterClient(clientID) })
}

func virtualModelsRule(enabled bool, aliases []string, keep ...string) *virtualmodels.Rule {
	rule := virtualmodels.NewRule(enabled, false)
	for _, alias := range aliases {
		rule.AddVirtualModel(alias, virtualmodels.SetByAlias)
	}
	rule.AddKeep(keep)
	return rule
}

func virtualModelsInfos(ids ...string) []*ModelInfo {
	out := make([]*ModelInfo, 0, len(ids))
	for _, id := range ids {
		out = append(out, &ModelInfo{ID: id, Object: "model", OwnedBy: "test"})
	}
	return out
}

// virtualModelsListed is what both list loops show, restricted to ids with the given prefix (the global registry
// is shared by the package's tests).
func virtualModelsListed(t *testing.T, prefix string) []string {
	t.Helper()
	var fromMaps, fromInfos []string
	for _, model := range GetGlobalRegistry().GetAvailableModels("openai") {
		if id, _ := model["id"].(string); strings.HasPrefix(id, prefix) {
			fromMaps = append(fromMaps, id)
		}
	}
	for _, info := range GetGlobalRegistry().GetAvailableModelInfos() {
		if strings.HasPrefix(info.ID, prefix) {
			fromInfos = append(fromInfos, info.ID)
		}
	}
	sort.Strings(fromMaps)
	sort.Strings(fromInfos)
	if !slices.Equal(fromMaps, fromInfos) {
		t.Fatalf("the two list loops disagree: %v and %v", fromMaps, fromInfos)
	}
	return fromMaps
}

func virtualModelsGemini(t *testing.T, contains string) []string {
	t.Helper()
	var out []string
	for _, model := range GetGlobalRegistry().GetAvailableModels("gemini") {
		if name, _ := model["name"].(string); strings.Contains(name, contains) {
			out = append(out, name)
		}
	}
	sort.Strings(out)
	return out
}

// R1 and K5: with the switch off (and without any rule) everything is listed.
func TestProvimuxOnlyVirtualModelsOffListsAll(t *testing.T) {
	virtualModelsReset(t)
	virtualModelsRegister(t, "r1-acct", virtualModelsInfos("r1-opus", "r1-gpt"))
	if got := virtualModelsListed(t, "r1-"); !slices.Equal(got, []string{"r1-gpt", "r1-opus"}) {
		t.Fatalf("no rule: %v", got)
	}
	SetProvimuxVirtualModelsRule(virtualModelsRule(false, []string{"r1-opus"}))
	if got := virtualModelsListed(t, "r1-"); !slices.Equal(got, []string{"r1-gpt", "r1-opus"}) {
		t.Fatalf("off: %v", got)
	}
}

// The catalog a plugin asks for (host.model.catalog) leaves out what the lists leave out, asked with a provider or
// without one.
func TestProvimuxOnlyVirtualModelsPluginCatalog(t *testing.T) {
	virtualModelsReset(t)
	virtualModelsRegister(t, "cat-acct", virtualModelsInfos("cat-mine", "cat-held"))
	check := func(state string, want ...string) {
		t.Helper()
		for asked, entries := range map[string][]AvailableModelCatalogEntry{
			"every provider": GetGlobalRegistry().GetAvailableModelCatalog(),
			"one provider":   GetGlobalRegistry().GetAvailableModelCatalogByProvider("test"),
		} {
			var got []string
			for _, entry := range entries {
				if strings.HasPrefix(entry.Info.ID, "cat-") {
					got = append(got, entry.Info.ID)
				}
			}
			if !slices.Equal(got, want) {
				t.Errorf("%s, %s: %v, want %v", state, asked, got, want)
			}
		}
	}
	check("no rule", "cat-held", "cat-mine")
	SetProvimuxVirtualModelsRule(virtualModelsRule(true, []string{"cat-mine"}))
	check("on", "cat-mine")
	SetProvimuxVirtualModelsRule(virtualModelsRule(false, []string{"cat-mine"}))
	check("off", "cat-held", "cat-mine")
}

// The list gate is the rule's predicate: exact names, suffixed spellings through their base, copies under a
// prefix the config declares; the registry's alias flag decides nothing.
func TestProvimuxOnlyVirtualModelsListGate(t *testing.T) {
	virtualModelsReset(t)
	rule := virtualModelsRule(true, []string{"g-mine"}, "g-local-base")
	rule.AddPrefix("g-crew")
	SetProvimuxVirtualModelsRule(rule)
	virtualModelsRegister(t, "g-acct", []*ModelInfo{
		{ID: "g-mine"}, {ID: "G-MINE"}, {ID: "g-local-base(high)"}, {ID: "g-crew/g-mine"}, {ID: "g-solo/g-mine"},
		{ID: "g-flagged", OAuthAlias: "g-flagged"}, {ID: "g-other"},
	})
	listed := append(virtualModelsListed(t, "g-"), virtualModelsListed(t, "G-")...)
	if !slices.Equal(listed, []string{"g-crew/g-mine", "g-local-base(high)", "g-mine"}) {
		t.Fatalf("listed %v", listed)
	}
}

// E and the fourth review's case (section 18): the Gemini format names a model by Name, falling back to the
// id. A plugin model whose provider-native Name differs from its kept id, and a key alias spelled
// "models/x" whose shown name "x" is not served, are left out of the Gemini list (and so of its detail, which
// reads that list), so list, detail and generation agree; the other formats list the kept id.
func TestProvimuxOnlyVirtualModelsGeminiNames(t *testing.T) {
	virtualModelsReset(t)
	SetProvimuxVirtualModelsRule(virtualModelsRule(true, []string{"models/e-gemini-2.5-pro"}, "e-public-name", "e-kept"))
	virtualModelsRegister(t, "plugin:e:demo:executor", []*ModelInfo{{ID: "e-public-name", Name: "e-vendor-native-name", Object: "model"},
		{ID: "e-kept", Name: "models/e-kept", Object: "model"}})
	virtualModelsRegister(t, "e-key", []*ModelInfo{{ID: "models/e-gemini-2.5-pro", Object: "model"}})
	if got := virtualModelsGemini(t, "e-"); !slices.Equal(got, []string{"models/e-kept"}) {
		t.Fatalf("gemini %v", got)
	}
	if got := virtualModelsListed(t, "e-"); !slices.Equal(got, []string{"e-kept", "e-public-name"}) {
		t.Fatalf("openai %v", got)
	}
	// Kept as the name the Gemini format shows, the alias is listed there and generated under it.
	SetProvimuxVirtualModelsRule(virtualModelsRule(true, []string{"models/e-gemini-2.5-pro"}, "e-gemini-2.5-pro"))
	if got := virtualModelsGemini(t, "e-gemini"); !slices.Equal(got, []string{"models/e-gemini-2.5-pro"}) {
		t.Fatalf("gemini, kept as shown: %v", got)
	}
	SetProvimuxVirtualModelsRule(virtualModelsRule(false, nil))
	if got := virtualModelsGemini(t, "e-"); len(got) != 3 {
		t.Fatalf("off: gemini %v", got)
	}
}

// R10 and O4: zero virtual models with the switch on serves nothing and warns at every rule set (every reload);
// an ignored keep entry is logged then too. With the switch off a reload logs nothing about the setting.
func TestProvimuxOnlyVirtualModelsWarnings(t *testing.T) {
	virtualModelsReset(t)
	hook := logtest.NewGlobal()
	t.Cleanup(hook.Reset)
	count := func(text string) int {
		n := 0
		for _, entry := range hook.AllEntries() {
			if strings.Contains(entry.Message, text) {
				n++
			}
		}
		return n
	}
	virtualModelsRegister(t, "r10-acct", virtualModelsInfos("r10-a", "r10-b"))
	SetProvimuxVirtualModelsRule(virtualModelsRule(true, nil))
	if got := virtualModelsListed(t, "r10-"); len(got) != 0 {
		t.Fatalf("zero virtual models listed %v", got)
	}
	SetProvimuxVirtualModelsRule(virtualModelsRule(true, nil, "a*", "auto"))
	if n := count("sets no virtual model"); n != 2 {
		t.Fatalf("zero-virtual-models warnings = %d, want one per rule set", n)
	}
	if n := count("is ignored"); n != 2 {
		t.Fatalf("ignored keep warnings = %d", n)
	}
	hook.Reset()
	SetProvimuxVirtualModelsRule(virtualModelsRule(false, nil, "a*", ""))
	SetProvimuxVirtualModelsRule(nil)
	SetProvimuxVirtualModelsRule(virtualmodels.NewRule(true, true))
	for _, entry := range hook.AllEntries() {
		if entry.Level <= log.InfoLevel && strings.Contains(entry.Message, "only-virtual-models") {
			t.Fatalf("off or Home logged: %q", entry.Message)
		}
	}
}

// Home mode: the rule does not apply.
func TestProvimuxOnlyVirtualModelsHomeDoesNotApply(t *testing.T) {
	virtualModelsReset(t)
	SetProvimuxVirtualModelsRule(virtualmodels.NewRule(true, true))
	virtualModelsRegister(t, "home-acct", virtualModelsInfos("home-a"))
	if got := virtualModelsListed(t, "home-"); len(got) != 1 {
		t.Fatalf("home: %v", got)
	}
	rule, _, refused := ProvimuxVirtualModelsView()
	if !rule.Enabled() || !rule.Home() || rule.Applies() || refused != nil {
		t.Fatalf("home rule %+v", rule)
	}
}

// K6: SetProvimuxVirtualModelsRule alone, with nothing registering, moves the next list; a list cached before is
// gone. An off-to-off commit leaves the list cache warm.
func TestProvimuxOnlyVirtualModelsNoLag(t *testing.T) {
	virtualModelsReset(t)
	virtualModelsRegister(t, "k6-acct", virtualModelsInfos("k6-mine", "k6-held"))
	off := virtualModelsRule(false, []string{"k6-mine"})
	off.SetSource("hash-off")
	SetProvimuxVirtualModelsRule(off)
	if got := virtualModelsListed(t, "k6-"); len(got) != 2 { // the list is cached now
		t.Fatalf("off: %v", got)
	}
	epoch := GetGlobalRegistry().ClientRegistrationEpoch("k6-acct")
	on := virtualModelsRule(true, []string{"k6-mine"})
	on.SetSource("hash-on")
	SetProvimuxVirtualModelsRule(on)
	if got := virtualModelsListed(t, "k6-"); !slices.Equal(got, []string{"k6-mine"}) {
		t.Fatalf("on, with no registration: %v", got)
	}
	rule, _, _ := ProvimuxVirtualModelsView()
	if rule.Source() != "hash-on" || rule.Generation() != 2 {
		t.Fatalf("in force: %q generation %d", rule.Source(), rule.Generation())
	}
	SetProvimuxVirtualModelsRule(off)
	if got := virtualModelsListed(t, "k6-"); len(got) != 2 {
		t.Fatalf("off again: %v", got)
	}
	generation := GetGlobalRegistry().GetGeneration()
	SetProvimuxVirtualModelsRule(virtualModelsRule(false, []string{"k6-other"}))
	if GetGlobalRegistry().GetGeneration() != generation {
		t.Fatal("an off-to-off commit cleared the list cache")
	}
	if GetGlobalRegistry().ClientRegistrationEpoch("k6-acct") != epoch {
		t.Fatal("a rule change registered the account again")
	}
}

// auto under a rule: the newest available model the rule serves, judged with that rule alone.
func TestProvimuxOnlyVirtualModelsAutoUnderARule(t *testing.T) {
	virtualModelsReset(t)
	virtualModelsRegister(t, "auto-acct", []*ModelInfo{{ID: "auto-old", Created: 1}, {ID: "auto-new", Created: 2}, {ID: "auto-newest-not-his", Created: 3}})
	rule := virtualModelsRule(true, nil, "auto-old", "auto-new")
	SetProvimuxVirtualModelsRule(virtualModelsRule(true, nil)) // the rule in force serves nothing; the given value decides
	if got := ProvimuxFirstServedUnder(rule); got != "auto-new" {
		t.Fatalf("auto under the given rule: %q", got)
	}
	if got := ProvimuxFirstServedUnder(virtualModelsRule(true, nil, "nobody")); got != "" {
		t.Fatalf("nothing served: %q", got)
	}
}

// Rule changes concurrent with registrations, lists and status readings (run with -race): one list is built
// under one rule.
func TestProvimuxOnlyVirtualModelsConcurrent(t *testing.T) {
	virtualModelsReset(t)
	on := virtualModelsRule(true, []string{"conc-mine"})
	off := virtualModelsRule(false, []string{"conc-mine"})
	var wg sync.WaitGroup
	for w := range 4 {
		wg.Go(func() {
			for i := range 200 {
				id := fmt.Sprintf("conc-%d-%d", w, i%5)
				GetGlobalRegistry().RegisterClient(id, "test", virtualModelsInfos("conc-mine", "conc-held"))
				if i%3 == 0 {
					GetGlobalRegistry().UnregisterClient(id)
				}
			}
		})
	}
	wg.Go(func() {
		for i := range 400 {
			if i%2 == 0 {
				SetProvimuxVirtualModelsRule(on)
			} else {
				SetProvimuxVirtualModelsRule(off)
			}
		}
	})
	for range 2 {
		wg.Go(func() {
			for range 400 {
				var ids []string
				for _, model := range GetGlobalRegistry().GetAvailableModels("openai") {
					if id, _ := model["id"].(string); strings.HasPrefix(id, "conc-") {
						ids = append(ids, id)
					}
				}
				sort.Strings(ids)
				if !slices.Equal(ids, []string{"conc-mine"}) && !slices.Equal(ids, []string{"conc-held", "conc-mine"}) && len(ids) != 0 {
					t.Errorf("a list mixes rules: %v", ids)
					return
				}
				ProvimuxVirtualModelsView()
			}
		})
	}
	wg.Wait()
	for w := range 4 {
		for i := range 5 {
			GetGlobalRegistry().UnregisterClient(fmt.Sprintf("conc-%d-%d", w, i))
		}
	}
}

// namesOnOffFactor is how much slower than the switched-off list the switched-on list of the same registry may be.
// The switch on lists one name and skips 9,999 with one predicate call each, while the switch off lists all
// 10,000, so on is the faster of the two: 0.22 to 0.37 of off on arm64 and 0.23 to 0.28 on amd64 (2026-11-25), about
// four times below the factor. Each regression tried fails it: a gate that looks a skipped name up once per account,
// as the build did before the index (only-virtual-models.md 16.11), 2.25 to 2.51; one that scans every registration
// for each name (quadratic), 333.
const namesOnOffFactor = 1.5

// 16.7, with the switch on: a guard against a gross regression of the list's cost, not a measurement (the
// benchmarks BenchmarkProvimuxVirtualModelsUncachedListOn and BenchmarkProvimuxO2UncachedGetAvailableModels hold the
// figures). For the same registry of 20 accounts of 500 unserved names, the median of 15 uncached lists with the
// switch on must stay within namesOnOffFactor times the median with the switch off, measured interleaved in the
// same process, so the machine's speed and load cancel out. A fixed wall-clock bound (it was 1 ms) cannot hold on
// a shared runner: the same list took 0.8 to 1.5 ms on GitHub's and about 1.1 ms on the owner's Mac.
func TestProvimuxOnlyVirtualModelsListBoundSwitchOn(t *testing.T) {
	if testing.Short() || namesRaceDetector {
		t.Skip("timing")
	}
	virtualModelsReset(t)
	namesBenchAccounts(t, 20, 500)
	reg := GetGlobalRegistry()
	uncached := func(want int) time.Duration {
		reg.mutex.Lock()
		reg.invalidateAvailableModelsCacheLocked()
		reg.mutex.Unlock()
		start := time.Now()
		models := reg.GetAvailableModels("openai")
		took := time.Since(start)
		if len(models) != want {
			t.Fatalf("listed %d, want %d", len(models), want)
		}
		return took
	}
	on, off := virtualModelsRule(true, []string{"bench-0-0"}), virtualModelsRule(false, []string{"bench-0-0"})
	var onTimes, offTimes []time.Duration
	for range 15 {
		SetProvimuxVirtualModelsRule(off)
		offTimes = append(offTimes, uncached(20*500))
		SetProvimuxVirtualModelsRule(on)
		onTimes = append(onTimes, uncached(1))
	}
	median := func(d []time.Duration) time.Duration {
		slices.Sort(d)
		return d[len(d)/2]
	}
	onMedian, offMedian := median(onTimes), median(offTimes)
	t.Logf("uncached list, 20 accounts x 500 unserved names: switch on %v, switch off %v (medians of 15), ratio %.2f, allowed %.1f",
		onMedian, offMedian, float64(onMedian)/float64(offMedian), namesOnOffFactor)
	if float64(onMedian) > namesOnOffFactor*float64(offMedian) {
		t.Fatalf("the switched-on list took %v, more than %.1f times the switched-off list of the same registry (%v)",
			onMedian, namesOnOffFactor, offMedian)
	}
}

// With the switch on: the list of O2, and an uncached GetAvailableModels.
func BenchmarkProvimuxVirtualModelsGetAvailableModelInfosOn(b *testing.B) {
	ResetProvimuxVirtualModels()
	b.Cleanup(ResetProvimuxVirtualModels)
	namesBenchAccounts(b, 20, 500)
	SetProvimuxVirtualModelsRule(virtualModelsRule(true, []string{"bench-0-0"}))
	reg := GetGlobalRegistry()
	b.ReportAllocs()
	for b.Loop() {
		reg.GetAvailableModelInfos()
	}
}

func BenchmarkProvimuxVirtualModelsUncachedListOn(b *testing.B) {
	ResetProvimuxVirtualModels()
	b.Cleanup(ResetProvimuxVirtualModels)
	namesBenchAccounts(b, 20, 500)
	SetProvimuxVirtualModelsRule(virtualModelsRule(true, []string{"bench-0-0"}))
	reg := GetGlobalRegistry()
	b.ReportAllocs()
	for b.Loop() {
		reg.mutex.Lock()
		reg.invalidateAvailableModelsCacheLocked()
		reg.mutex.Unlock()
		reg.GetAvailableModels("openai")
	}
}
