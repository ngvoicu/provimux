package cliproxy

import (
	"fmt"
	"net/http"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/modellists"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

func liveFirstAccount(t *testing.T, provider, id string) *coreauth.Auth {
	a := &coreauth.Auth{ID: id, Provider: provider, Status: coreauth.StatusActive}
	if provider == "gemini" {
		a.Attributes = map[string]string{"auth_kind": "apikey", "api_key": "test-key-" + id}
	} else {
		a.FileName = id
		a.Attributes = map[string]string{"auth_kind": "oauth", "path": filepath.Join(t.TempDir(), id)}
		a.Metadata = map[string]any{"type": "claude", "access_token": "sk-ant-oat01-test-" + id, "expired": sentFar()}
	}
	return a
}

func liveFirstList(t *testing.T, a *coreauth.Auth, ids ...string) liveModelList {
	t.Helper()
	var rows []string
	for _, id := range ids {
		if a.Provider == "gemini" {
			rows = append(rows, fmt.Sprintf(`{"name":"models/%s","supportedGenerationMethods":["generateContent"]}`, id))
		} else {
			rows = append(rows, fmt.Sprintf(`{"id":%q,"display_name":%q}`, id, "Vendor "+id))
		}
	}
	var list liveModelList
	var err error
	if a.Provider == "gemini" {
		list, err = parseGeminiLiveModelList([][]byte{[]byte(`{"models":[` + strings.Join(rows, ",") + `]}`)}, liveModelListNow())
	} else {
		list, err = parseClaudeLiveModelList([]byte(`{"data":[`+strings.Join(rows, ",")+`]}`), liveModelListNow())
	}
	if err != nil {
		t.Fatal(err)
	}
	list.identity = liveModelListIdentity(a)
	return list
}

func TestProvimuxLiveFirstFallback(t *testing.T) {
	for _, provider := range []string{"gemini", "claude"} {
		t.Run(provider, func(t *testing.T) {
			provimuxLiveReset(t)
			provimuxPublishedReset(t)
			liveModelLists.cache.Store(modellists.NewStore(t.TempDir()))
			s := &Service{}
			a := liveFirstAccount(t, provider, "live-first.json")
			cfg := provimuxOn()
			cfg.Models.PublishedLists = new(true)
			catalog := registry.GetStaticModelDefinitionsByChannel(provider)
			first, second := catalog[0], catalog[1]
			const novel = "Novel-Case"
			list := liveFirstList(t, a, novel, second.ID, first.ID, "new-second")
			// A similarly named model learned by a sibling is never a static definition.
			registry.SetProvimuxLearnedModels(provider, []*ModelInfo{{ID: novel, MaxCompletionTokens: 123, Thinking: &registry.ThinkingSupport{Max: 456}}})
			list.extra[1].MaxCompletionTokens, list.extra[1].OutputTokenLimit = 1, 1
			list.extra[1].Thinking = &registry.ThinkingSupport{Levels: []string{"low"}}
			check := func(stage string, cfg *config.Config, a *coreauth.Auth, calls int, ids ...string) []*ModelInfo {
				t.Helper()
				count := 0
				got := s.liveFirstModels(cfg, a, func() []*ModelInfo {
					count++
					return catalog[:2]
				})
				t.Logf("%s static getter calls=%d", stage, count)
				if count != calls || !slices.Equal(liveIDs(got), ids) {
					t.Fatalf("%s: calls=%d ids=%v, want %d %v", stage, count, liveIDs(got), calls, ids)
				}
				return got
			}
			shard := modellists.ListingProvider(provider)
			published := provimuxV3Provider(shard, provimuxTestRow{ID: "extra-published-only", Window: new(int64(4000))})
			provimuxActiveReadings.set(nil, true, provimuxBuildTestCatalog(t, published), false, time.Time{}, nil)
			check("cold", cfg, a, 1, first.ID, second.ID)
			var err error
			if provider == "gemini" {
				_, err = parseGeminiLiveModelList([][]byte{provimuxFixture(t, "gemini-page1.json")}, liveModelListNow())
			} else {
				_, err = parseClaudeLiveModelList([]byte(`{"data":[{"id":"partial"}],"has_more":true}`), liveModelListNow())
			}
			if err == nil {
				t.Fatal("incomplete vendor list was accepted")
			}
			liveModelLists.fail(a.ID, liveModelListCredential(a), liveModelListNow())
			check("failed", cfg, a, 1, first.ID, second.ID)
			liveModelLists.put(a.ID, list)
			checkLive := func(stage string) {
				t.Helper()
				rows := check(stage, cfg, a, 0, first.ID, second.ID, novel, "new-second")
				if rows[2].Thinking != nil || rows[2].MaxCompletionTokens != 0 || !reflect.DeepEqual(rows[1].Thinking, second.Thinking) ||
					rows[1].MaxCompletionTokens != second.MaxCompletionTokens || rows[1].OutputTokenLimit != second.OutputTokenLimit {
					t.Fatalf("wire capabilities: known=%+v learned=%+v", rows[1], rows[2])
				}
			}
			checkLive("memory")
			liveModelLists.fail(a.ID, liveModelListCredential(a), liveModelListNow())
			checkLive("failed refresh with a usable list")
			check("disabled", provimuxOff(), a, 1, first.ID, second.ID)
			home := provimuxOn()
			home.Home.Enabled = true
			check("Home", home, a, 1, first.ID, second.ID)
			other := liveFirstAccount(t, provider, "another.json")
			other.ID = a.ID
			check("replaced", cfg, other, 1, first.ID, second.ID)
			partial := list
			partial.ids = map[string]struct{}{first.ID: {}, novel: {}}
			partial.extra = nil
			liveModelLists.put(a.ID, partial)
			check("ID only", cfg, a, 1, first.ID)
			expired := list
			expired.fetchedAt = liveModelListNow().Add(-liveModelListMaxAge)
			liveModelLists.put(a.ID, expired)
			check("expired", cfg, a, 1, first.ID, second.ID)
			liveModelLists.writeCached(list)
			liveModelLists.forget(nil)
			checkLive("disk")
		})
	}
}

func TestProvimuxLiveFirstProtocol3(t *testing.T) {
	for _, provider := range []string{"gemini", "claude"} {
		t.Run(provider, func(t *testing.T) {
			provimuxLiveReset(t)
			provimuxPublishedReset(t)
			t.Setenv("WRITABLE_PATH", t.TempDir())
			h := newSentHarness(t, "models:\n  live-lists: true\n  published-lists: true\n")
			s := h.service
			pd := newProvimuxV3Transport()
			s.setTestReadingsTransport(pd)
			t.Cleanup(s.stopProvimuxReadings)
			a := h.register(liveFirstAccount(t, provider, "a-"+provider+".json"))
			b := h.register(liveFirstAccount(t, provider, "b-"+provider+".json"))
			id, other := provider+"-test-new-a", provider+"-test-new-b"
			if registry.ProvimuxRawCatalogModel(provider, id) != nil {
				t.Fatal("fixture is no longer new")
			}
			list := liveFirstList(t, a, id)
			// Leave the name open for the published reading.
			list.extra[0].DisplayName = ""
			liveModelLists.put(a.ID, list)
			liveModelLists.put(b.ID, liveFirstList(t, b, other))
			provimuxUpdateLearnedModels(provider)
			s.registerModelsForAuth(t.Context(), a)
			s.registerModelsForAuth(t.Context(), b)
			shard := modellists.ListingProvider(provider)
			now := time.Now().Add(-time.Minute)
			publish := func(output int64) {
				t.Helper()
				now = now.Add(time.Second)
				pd.serveListings("", now, provimuxV3Provider(shard,
					provimuxTestRow{ID: id, Name: new("Published name"), Window: new(int64(65536)), Output: &output,
						InputModalities: []string{"text", "image"}, OutputModalities: []string{"text"}},
					provimuxTestRow{ID: "unlisted-in-vendor"}))
				s.refreshProvimuxReadingsNow(t.Context(), s.cfg)
				if _, state := s.ProvimuxReadings(); state.Err != nil {
					t.Fatal(state.Err)
				}
			}
			publish(8192)
			if !slices.Equal(provimuxRegistered(a), []string{id}) || !slices.Equal(provimuxRegistered(b), []string{other}) {
				t.Fatalf("registration crossed account boundaries: %v %v", provimuxRegistered(a), provimuxRegistered(b))
			}
			state, ok := (provimuxLiveListSource{}).ModelListLogin(a, true, true, true)
			if !ok || state.Source != "live" || state.Learned != 1 || len(state.Models) != 1 || len(state.Live) != 1 {
				t.Fatalf("status: %+v", state)
			}
			row := state.Models[0]
			if row.ID != id || !row.Learned || row.Source != "live" || row.Output != 8192 || row.Context != 65536 ||
				row.Name != "Published name" || !slices.Equal(row.Inputs, []string{"text", "image"}) {
				t.Fatalf("model: %+v", row)
			}
			for _, field := range []string{"context", "output", "input_modalities", "display_name"} {
				if row.Sources[field] != "published" {
					t.Fatalf("sources: %v", row.Sources)
				}
			}
			if provider == "claude" && row.Sources["output_modalities"] != "published" {
				t.Fatalf("published text output lost its source: %v", row.Sources)
			}
			code, _, raw := proto3Do(t, h, http.MethodGet, "/v1/models", "", sentClientKey, http.Header{"X-Provimux-Protocol": {"3"}})
			accounts := ojson.GetBytes(raw, `data.#(id=="`+id+`").accounts`).Array()
			if code != http.StatusOK || len(accounts) != 1 || accounts[0].Get("forecast.account").String() != a.ProvimuxAccountMarker() ||
				accounts[0].Get("forecast.expected").String() != shard+"/"+id || accounts[0].Get("forecast.model").String() != id {
				t.Fatalf("protocol 3: %d %s", code, raw)
			}
			publish(4096)
			if got := provimuxRegisteredModel(a, id); got == nil || got.MaxCompletionTokens != 4096 ||
				(provider == "gemini" && (got.InputTokenLimit != 65536 || got.OutputTokenLimit != 4096)) {
				t.Fatalf("refresh: %+v", got)
			}
			if provider == "claude" {
				s.cfg.OAuthSettings = map[string][]config.OAuthModelSetting{provider: {{Name: id, MaxContextLength: 3000}}}
				s.cfg.OAuthModelAlias = map[string][]config.OAuthModelAlias{provider: {{Name: id, Alias: "private-name", Fork: true}}}
				s.refreshModelRegistrationForAuth(a)
				capped := provimuxStatusRow(t, a, id)
				alias := provimuxRegisteredModel(a, "private-name")
				if capped.Context != 3000 || capped.Sources["context"] != "" || alias == nil || alias.MaxCompletionTokens != 4096 ||
					provimuxRegisteredModel(b, "private-name") != nil || registry.ProvimuxIsLearned(provider, "private-name") {
					t.Fatalf("configured cap or alias: %+v %+v", capped, alias)
				}
			}
			liveModelLists.put(a.ID, liveFirstList(t, a, provider+"-replacement"))
			provimuxUpdateLearnedModels(provider)
			s.refreshModelRegistrationForAuth(a)
			if provimuxRegisteredModel(a, id) != nil || registry.ProvimuxIsLearned(provider, id) || !slices.Equal(provimuxRegistered(b), []string{other}) {
				t.Fatal("a withdrawn model survived or the sibling account changed")
			}
		})
	}
}

func TestProvimuxLiveFirstNoBorrowedCapabilities(t *testing.T) {
	provimuxLiveReset(t)
	provimuxPublishedReset(t)
	t.Setenv("WRITABLE_PATH", t.TempDir())
	a := liveFirstAccount(t, "claude", "live-only.json")
	base := registry.GetClaudeModels()[0]
	variant := base.ID + "[1m]"
	foreign := registry.GetGeminiModels()[0].ID
	if registry.LookupStaticModelInfoByChannel(variant, "claude") == nil || registry.LookupStaticModelInfo(foreign) == nil {
		t.Fatal("fixture must exercise the family and shared lookups")
	}
	list := liveFirstList(t, a, variant, foreign)
	liveModelLists.put(a.ID, list)
	got := (&Service{}).liveFirstModels(provimuxOn(), a, func() []*ModelInfo {
		t.Fatal("unexpected fallback")
		return nil
	})
	if !slices.Equal(liveIDs(got), []string{variant, foreign}) {
		t.Fatalf("unexpected model identities: %v", liveIDs(got))
	}
	for _, m := range got {
		if m.Thinking != nil || m.MaxCompletionTokens != 0 || m.OutputTokenLimit != 0 || m.NativeCapabilities != nil || m.SupportsWebSearch {
			t.Fatalf("borrowed capabilities: %+v", m)
		}
	}
}

func TestProvimuxLiveFirstClaudeDescriptions(t *testing.T) {
	const sparse = `{"id":"claude-review-sparse"}`
	const described = `{"id":"claude-described","display_name":"Vendor"}`
	for _, tc := range []struct {
		name, rows string
		calls      int
		ids        []string
	}{
		{"raw", sparse, 1, []string{"claude-review-sparse"}},
		{"mixed", described + "," + sparse, 1, []string{"claude-described", "claude-review-sparse"}},
		{"legacy", sparse, 1, nil},
		{"name", described, 0, []string{"claude-described"}},
		{"limit", `{"id":"claude-limit","max_tokens":1234}`, 0, []string{"claude-limit"}},
		{"capabilities", `{"id":"claude-text","capabilities":{"image_input":{"supported":false}}}`, 0, []string{"claude-text"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := liveDispatchHarness(t)
			s := h.service
			a := h.register(liveFirstAccount(t, "claude", "sparse.json"))
			list, err := parseClaudeLiveModelList([]byte(`{"data":[`+tc.rows+`]}`), liveModelListNow())
			if err != nil {
				t.Fatal(err)
			}
			if tc.name == "legacy" {
				list.extra = nil
			}
			list.identity = liveModelListIdentity(a)
			liveModelLists.put(a.ID, list)
			provimuxUpdateLearnedModels(a.Provider)
			calls := 0
			got := s.liveFirstModels(s.cfg, a, func() []*ModelInfo {
				calls++
				return registry.GetClaudeModels()
			})
			if calls != tc.calls || !slices.Equal(liveIDs(got), tc.ids) {
				t.Fatalf("fallback calls=%d ids=%v, want %d %v", calls, liveIDs(got), tc.calls, tc.ids)
			}
			s.registerModelsForAuth(t.Context(), a)
			state, ok := (provimuxLiveListSource{}).ModelListLogin(a, true, true, true)
			if !ok || len(state.Models) != len(tc.ids) || len(state.Live) != len(list.ids) {
				t.Fatalf("unexpected status: %+v", state)
			}
			for _, row := range state.Models {
				if row.Sources["output_modalities"] != "" || row.ID == "claude-described" && row.Sources["display_name"] != "live" {
					t.Fatalf("unexpected field sources for %s: %v", row.ID, row.Sources)
				}
			}
			for _, vendor := range state.Live {
				if len(vendor.Outputs) != 0 {
					t.Fatalf("synthetic output reported as vendor data: %+v", vendor)
				}
			}
		})
	}
}
