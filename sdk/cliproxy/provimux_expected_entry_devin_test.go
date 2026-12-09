package cliproxy

import (
	"testing"

	moejson "github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/registry"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor/helps"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func buildDevinTestCatalog(t *testing.T, specs []struct {
	entry    string
	offerID  string
	variants []string
}) *readings.Catalog {
	t.Helper()
	byEntry := map[string]*readings.Reading{}
	order := make([]string, 0, len(specs))
	for pos, spec := range specs {
		r, ok := byEntry[spec.entry]
		if !ok {
			reading := provimuxTestReading("devin", spec.entry, nil, nil)
			byEntry[spec.entry] = &reading
			r = byEntry[spec.entry]
			order = append(order, spec.entry)
		}
		r.Offers = append(r.Offers, readings.Offer{
			ID:       spec.offerID,
			Position: pos,
			Entry:    &readings.EntryLink{Provider: "devin", Model: spec.entry},
			Variants: spec.variants,
		})
	}
	list := make([]readings.Reading, 0, len(order))
	for _, entry := range order {
		list = append(list, *byEntry[entry])
	}
	return provimuxBuildTestCatalog(t, readings.ProviderReadings{
		Provider: "devin",
		Listing:  &readings.Listing{Basis: "api"},
		Readings: list,
	})
}

func registerDevinOAuth(t *testing.T, h *sentHarness, id string, attrs map[string]string, meta map[string]any, models ...*registry.ModelInfo) *coreauth.Auth {
	t.Helper()
	mergedAttrs := map[string]string{"auth_kind": "oauth"}
	for k, v := range attrs {
		mergedAttrs[k] = v
	}
	mergedMeta := map[string]any{
		"api_key": "provimux-test-devin-key",
		"user_id": "provimux-test-user-" + id,
		"org_id":  "provimux-test-org",
	}
	for k, v := range meta {
		mergedMeta[k] = v
	}
	auth := h.register(&coreauth.Auth{
		ID:         id,
		FileName:   id + ".json",
		Provider:   "devin",
		Status:     coreauth.StatusActive,
		Attributes: mergedAttrs,
		Metadata:   mergedMeta,
	})
	if len(models) > 0 {
		registry.GetGlobalRegistry().RegisterClient(auth.ID, "devin", models)
	}
	return auth
}

func devinModelInfo(id string) *registry.ModelInfo {
	return &registry.ModelInfo{
		ID:            id,
		SourceModelID: id,
		Object:        "model",
		Type:          "devin",
		OwnedBy:       "devin",
	}
}

func TestProvimuxExpectedEntryDevinDirectAndProtocol3(t *testing.T) {
	h := newSentHarness(t, sentMatrixConfig)
	cat := buildDevinTestCatalog(t, []struct {
		entry    string
		offerID  string
		variants []string
	}{
		{
			entry:    "claude-fable-5-2",
			offerID:  "claude-fable-5-2",
			variants: []string{"claude-fable-5-2-low", "claude-fable-5-2-medium", "claude-fable-5-2-high", "claude-fable-5-2-xhigh", "claude-fable-5-2-max"},
		},
		{
			entry:    "swe-2-1",
			offerID:  "swe-2-1",
			variants: []string{"swe-2-1-low", "swe-2-1-medium", "swe-2-1-high", "swe-2-1-xhigh", "swe-2-1-max"},
		},
		{
			entry:    "swe-2-1-lightning",
			offerID:  "swe-2-1-lightning",
			variants: []string{"swe-2-1-low-lightning", "swe-2-1-medium-lightning", "swe-2-1-high-lightning", "swe-2-1-xhigh-lightning", "swe-2-1-max-lightning"},
		},
	})
	provimuxSetTestCatalog(t, h, cat)

	auth := registerDevinOAuth(t, h, "devin-direct", nil, nil,
		devinModelInfo("devin/claude-fable-5-2"),
		devinModelInfo("devin/swe-2-1"),
		devinModelInfo("devin/swe-2-1-lightning"),
	)
	for _, model := range []string{"devin/claude-fable-5-2", "devin/swe-2-1", "devin/swe-2-1-lightning"} {
		if got := h.service.coreManager.ProvimuxExpectedEntry(auth, model); got != model {
			t.Errorf("ProvimuxExpectedEntry(%q) = %q, want %q", model, got, model)
		}
	}
	if got := h.service.coreManager.ProvimuxExpectedEntry(auth, "devin/claude-fable-5-2(high)"); got != "devin/claude-fable-5-2" {
		t.Errorf("ProvimuxExpectedEntry(devin/claude-fable-5-2(high)) = %q, want %q", got, "devin/claude-fable-5-2")
	}

	body := reviewGetV3(t, h, "/v1/models", sentClientKey)
	var list struct {
		Data []struct {
			ID       string `json:"id"`
			Accounts []struct {
				Forecast map[string]any `json:"forecast"`
			} `json:"accounts"`
		} `json:"data"`
	}
	if err := moejson.Unmarshal(body, &list); err != nil {
		t.Fatalf("unmarshal protocol-3 /v1/models: %v", err)
	}
	marker := auth.ProvimuxAccountMarker()
	gotByModel := map[string]any{}
	for _, item := range list.Data {
		for _, acct := range item.Accounts {
			if acct.Forecast != nil && acct.Forecast["account"] == marker {
				gotByModel[item.ID] = acct.Forecast["expected"]
			}
		}
	}
	for _, model := range []string{"devin/claude-fable-5-2", "devin/swe-2-1", "devin/swe-2-1-lightning"} {
		if gotByModel[model] != model {
			t.Errorf("protocol-3 forecast.expected[%q] = %#v, want %q", model, gotByModel[model], model)
		}
	}
}

func TestProvimuxExpectedEntryDevinForkedAliasAndForceMapping(t *testing.T) {
	cat := buildDevinTestCatalog(t, []struct {
		entry    string
		offerID  string
		variants []string
	}{
		{
			entry:    "claude-fable-5-2",
			offerID:  "claude-fable-5-2",
			variants: []string{"claude-fable-5-2-low", "claude-fable-5-2-medium", "claude-fable-5-2-high", "claude-fable-5-2-xhigh", "claude-fable-5-2-max"},
		},
	})
	fableAlias := &registry.ModelInfo{
		ID:               "fable",
		SourceModelID:    "devin/claude-fable-5-2",
		OAuthAlias:       "fable",
		OAuthAliasSource: "devin/claude-fable-5-2",
		Object:           "model",
		Type:             "devin",
		OwnedBy:          "devin",
	}

	t.Run("forked alias resolves expected entry", func(t *testing.T) {
		h := newSentHarness(t, sentMatrixConfig)
		provimuxSetTestCatalog(t, h, cat)
		auth := registerDevinOAuth(t, h, "devin-fork",
			map[string]string{"model_aliases": `[{"name":"devin/claude-fable-5-2","alias":"fable","fork":true}]`},
			nil,
			devinModelInfo("devin/claude-fable-5-2"),
			fableAlias,
		)
		if got := h.service.coreManager.ProvimuxExpectedEntry(auth, "fable"); got != "devin/claude-fable-5-2" {
			t.Fatalf("ProvimuxExpectedEntry(fable) = %q, want %q", got, "devin/claude-fable-5-2")
		}
	})

	t.Run("force-mapping returns empty", func(t *testing.T) {
		h := newSentHarness(t, sentMatrixConfig)
		provimuxSetTestCatalog(t, h, cat)
		auth := registerDevinOAuth(t, h, "devin-force-mapping",
			map[string]string{"model_aliases": `[{"name":"devin/claude-fable-5-2","alias":"fable","fork":true,"force-mapping":true}]`},
			nil,
			devinModelInfo("devin/claude-fable-5-2"),
			fableAlias,
		)
		if got := h.service.coreManager.ProvimuxExpectedEntry(auth, "fable"); got != "" {
			t.Fatalf("ProvimuxExpectedEntry(fable) with force-mapping = %q, want empty", got)
		}
	})
}

func TestProvimuxExpectedEntryDevinFailClosedCases(t *testing.T) {
	fableAll := []string{"claude-fable-5-2-low", "claude-fable-5-2-medium", "claude-fable-5-2-high", "claude-fable-5-2-xhigh", "claude-fable-5-2-max"}

	t.Run("nil catalog", func(t *testing.T) {
		h := newSentHarness(t, sentMatrixConfig)
		provimuxSetTestCatalog(t, h, nil)
		auth := registerDevinOAuth(t, h, "devin-nil-cat", nil, nil, devinModelInfo("devin/claude-fable-5-2"))
		if got := h.service.coreManager.ProvimuxExpectedEntry(auth, "devin/claude-fable-5-2"); got != "" {
			t.Fatalf("got %q, want empty", got)
		}
	})

	t.Run("empty variants", func(t *testing.T) {
		h := newSentHarness(t, sentMatrixConfig)
		provimuxSetTestCatalog(t, h, buildDevinTestCatalog(t, []struct {
			entry, offerID string
			variants       []string
		}{
			{entry: "claude-fable-5-2", offerID: "claude-fable-5-2", variants: []string{}},
		}))
		auth := registerDevinOAuth(t, h, "devin-empty-variants", nil, nil, devinModelInfo("devin/claude-fable-5-2"))
		if got := h.service.coreManager.ProvimuxExpectedEntry(auth, "devin/claude-fable-5-2"); got != "" {
			t.Fatalf("got %q, want empty", got)
		}
	})

	t.Run("missing one effort variant", func(t *testing.T) {
		h := newSentHarness(t, sentMatrixConfig)
		provimuxSetTestCatalog(t, h, buildDevinTestCatalog(t, []struct {
			entry, offerID string
			variants       []string
		}{
			{entry: "claude-fable-5-2", offerID: "claude-fable-5-2", variants: []string{"claude-fable-5-2-low", "claude-fable-5-2-medium", "claude-fable-5-2-high", "claude-fable-5-2-xhigh"}},
			{entry: "swe-2-1-lightning", offerID: "swe-2-1-lightning", variants: []string{"swe-2-1-low-lightning", "swe-2-1-medium-lightning", "swe-2-1-high-lightning", "swe-2-1-xhigh-lightning"}},
		}))
		auth := registerDevinOAuth(t, h, "devin-missing-max", nil, nil,
			devinModelInfo("devin/claude-fable-5-2"),
			devinModelInfo("devin/swe-2-1-lightning"),
		)
		for _, model := range []string{"devin/claude-fable-5-2", "devin/swe-2-1-lightning"} {
			if got := h.service.coreManager.ProvimuxExpectedEntry(auth, model); got != "" {
				t.Fatalf("%s: got %q, want empty", model, got)
			}
		}
	})

	t.Run("variants split across two entries", func(t *testing.T) {
		h := newSentHarness(t, sentMatrixConfig)
		provimuxSetTestCatalog(t, h, buildDevinTestCatalog(t, []struct {
			entry, offerID string
			variants       []string
		}{
			{entry: "claude-fable-5-2", offerID: "claude-fable-5-2", variants: []string{"claude-fable-5-2-low", "claude-fable-5-2-medium", "claude-fable-5-2-high", "claude-fable-5-2-xhigh"}},
			{entry: "claude-fable-5-2-max-tier", offerID: "claude-fable-5-2-max-tier", variants: []string{"claude-fable-5-2-max"}},
		}))
		auth := registerDevinOAuth(t, h, "devin-split-entries", nil, nil, devinModelInfo("devin/claude-fable-5-2"))
		if got := h.service.coreManager.ProvimuxExpectedEntry(auth, "devin/claude-fable-5-2"); got != "" {
			t.Fatalf("got %q, want empty", got)
		}
	})

	t.Run("private alias absent from catalog", func(t *testing.T) {
		h := newSentHarness(t, sentMatrixConfig)
		provimuxSetTestCatalog(t, h, buildDevinTestCatalog(t, []struct {
			entry, offerID string
			variants       []string
		}{
			{entry: "claude-haiku-4-5", offerID: "claude-haiku-4-5", variants: []string{}},
		}))
		auth := registerDevinOAuth(t, h, "devin-private-alias", nil, nil, devinModelInfo("devin/claude-haiku-4-5"))
		if got := h.service.coreManager.ProvimuxExpectedEntry(auth, "devin/claude-haiku-4-5"); got != "" {
			t.Fatalf("got %q, want empty when MODEL_PRIVATE_11 is absent", got)
		}
	})

	t.Run("claude-opus-4-6-1m missing thinking-1m variant", func(t *testing.T) {
		h := newSentHarness(t, sentMatrixConfig)
		bareOnly := buildDevinTestCatalog(t, []struct {
			entry, offerID string
			variants       []string
		}{
			{entry: "claude-opus-4-6-1m", offerID: "claude-opus-4-6-1m", variants: []string{}},
		})
		provimuxSetTestCatalog(t, h, bareOnly)
		if uid := helps.ResolveDevinChatModelUID("devin/claude-opus-4-6-1m", "", 0); uid != "claude-opus-4-6-1m" {
			t.Fatalf("fixture: budget 0 resolved to %q", uid)
		}
		for _, budget := range []int{1024, 8192, 32768, 100000} {
			if uid := helps.ResolveDevinChatModelUID("devin/claude-opus-4-6-1m", "", budget); uid != "claude-opus-4-6-thinking-1m" {
				t.Fatalf("fixture: budget %d resolved to %q", budget, uid)
			}
		}
		auth := registerDevinOAuth(t, h, "devin-opus-1m", nil, nil,
			devinModelInfo("devin/claude-opus-4-6-1m"),
			devinModelInfo("devin/claude-opus-4-6-1m(8192)"),
			devinModelInfo("devin/claude-opus-4-6-1m(unknown)"),
		)
		for _, model := range []string{"devin/claude-opus-4-6-1m", "devin/claude-opus-4-6-1m(8192)", "devin/claude-opus-4-6-1m(unknown)"} {
			if got := h.service.coreManager.ProvimuxExpectedEntry(auth, model); got != "" {
				t.Fatalf("%s: got %q, want empty without claude-opus-4-6-thinking-1m", model, got)
			}
		}
		withThinking := buildDevinTestCatalog(t, []struct {
			entry, offerID string
			variants       []string
		}{
			{entry: "claude-opus-4-6-1m", offerID: "claude-opus-4-6-1m", variants: []string{"claude-opus-4-6-thinking-1m"}},
		})
		provimuxSetTestCatalog(t, h, withThinking)
		if got := h.service.coreManager.ProvimuxExpectedEntry(auth, "devin/claude-opus-4-6-1m"); got != "devin/claude-opus-4-6-1m" {
			t.Fatalf("with thinking-1m present: got %q, want %q", got, "devin/claude-opus-4-6-1m")
		}
	})

	t.Run("explicit fast suffixes always fail closed", func(t *testing.T) {
		h := newSentHarness(t, sentMatrixConfig)
		withFast := append(append([]string(nil), fableAll...), "claude-fable-5-2-fast", "claude-fable-5-2-medium-fast", "claude-fable-5-2-high-fast")
		provimuxSetTestCatalog(t, h, buildDevinTestCatalog(t, []struct {
			entry, offerID string
			variants       []string
		}{
			{entry: "claude-fable-5-2", offerID: "claude-fable-5-2", variants: withFast},
		}))
		fastModels := []string{
			"devin/claude-fable-5-2-fast",
			"devin/claude-fable-5-2-high-fast",
			"devin/claude-fable-5-2(fast)",
			"devin/claude-fable-5-2(high-fast)",
			"devin/claude-fable-5-2:fast",
			"devin/claude-fable-5-2:high-fast",
			"devin/claude-fable-5-2-fast(high)",
		}
		infos := make([]*registry.ModelInfo, 0, len(fastModels))
		for _, m := range fastModels {
			infos = append(infos, devinModelInfo(m))
		}
		auth := registerDevinOAuth(t, h, "devin-fast", nil, nil, infos...)
		for _, model := range fastModels {
			if got := h.service.coreManager.ProvimuxExpectedEntry(auth, model); got != "" {
				t.Fatalf("%s: got %q, want empty", model, got)
			}
		}
	})

	t.Run("non-default host, scheme, port, metadata fallback quirk, and non-oauth kind", func(t *testing.T) {
		cases := []struct {
			name  string
			attrs map[string]string
			meta  map[string]any
		}{
			{name: "third-party attribute host", attrs: map[string]string{"base_url": "https://proxy.example.invalid"}},
			{name: "http scheme", attrs: map[string]string{"base_url": "http://server.codeium.com"}},
			{name: "explicit port 443", attrs: map[string]string{"base_url": "https://server.codeium.com:443"}},
			{name: "explicit port 8443", attrs: map[string]string{"base_url": "https://server.codeium.com:8443"}},
			{
				name:  "default attribute base_url falls through to metadata base_url",
				attrs: map[string]string{"base_url": helps.DevinDefaultBaseURL},
				meta:  map[string]any{"base_url": "https://proxy.example.invalid"},
			},
			{name: "non-oauth auth kind", attrs: map[string]string{"auth_kind": "apikey"}},
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				h := newSentHarness(t, sentMatrixConfig)
				provimuxSetTestCatalog(t, h, buildDevinTestCatalog(t, []struct {
					entry, offerID string
					variants       []string
				}{
					{entry: "claude-fable-5-2", offerID: "claude-fable-5-2", variants: fableAll},
				}))
				auth := registerDevinOAuth(t, h, "devin-host-check", tc.attrs, tc.meta, devinModelInfo("devin/claude-fable-5-2"))
				if got := h.service.coreManager.ProvimuxExpectedEntry(auth, "devin/claude-fable-5-2"); got != "" {
					t.Fatalf("got %q, want empty", got)
				}
			})
		}
	})

	t.Run("meta, copilot, and antigravity remain empty", func(t *testing.T) {
		h := newSentHarness(t, sentMatrixConfig)
		logins := sentLogins(t, h)
		logins["copilot"] = sentCopilot(t, h, "provimux-test-copilot")
		for _, tc := range []struct {
			login, model string
		}{
			{"meta", "provimux-test-meta-login"},
			{"copilot", "copilot/provimux-test-copilot"},
			{"antigravity", "provimux-test-antigravity"},
		} {
			if got := h.service.coreManager.ProvimuxExpectedEntry(logins[tc.login], tc.model); got != "" {
				t.Fatalf("%s (%s): got %q, want empty", tc.login, tc.model, got)
			}
		}
	})
}
