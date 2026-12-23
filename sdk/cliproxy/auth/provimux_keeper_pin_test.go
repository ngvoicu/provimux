package auth

import (
	"fmt"
	"testing"
	"time"

	internalconfig "github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	session "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
)

// keeperTestTurn's records state no cache lifetime, so the affinity TTL alone
// decides when they expire.
func keeperTestTurn(m *Manager, caller, model, sessionID string) *KeeperTurn {
	m.mu.RLock()
	authority := m.keeperAuthorityLocked()
	m.mu.RUnlock()
	turn := &KeeperTurn{manager: m, authority: authority, key: keeperKey{Caller: caller, Model: model,
		Identity: session.KeeperIdentity{Family: "pi", Role: "root", Session: sessionID}}}
	wire := &keeperpin.Wire{Model: model}
	wire.ValidTerminal.Store(true)
	turn.SetWinner(&KeeperWinner{AuthID: "credential", Model: model, Wire: wire, Authority: authority})
	return turn
}

func TestKeeperPinTableExpiryCapacityAndCompareTouch(t *testing.T) {
	m := NewManager(nil, nil, nil)
	m.SetConfig(&internalconfig.Config{Routing: internalconfig.RoutingConfig{SessionAffinityTTL: "1m"}})
	turn := keeperTestTurn(m, "caller", "model", "oldest")
	turn.Finish(true)
	book := &m.keeperAnswers
	old := book.rows[turn.key]
	old.idleSince = time.Now().Add(-30 * time.Second)
	for i := range keeperCapacity {
		keeperTestTurn(m, "caller", "model", fmt.Sprint(i)).Finish(true)
	}
	if len(book.rows) != keeperCapacity || book.rows[turn.key] != nil {
		t.Fatalf("capacity=%d eldest=%v", len(book.rows), book.rows[turn.key])
	}
	turn.touch(old)
	if book.rows[turn.key] != nil {
		t.Fatal("late touch revived evicted row")
	}
	turn.Finish(true)
	fresh := book.rows[turn.key]
	stamp := time.Now().Add(-time.Minute)
	fresh.idleSince = stamp
	turn.touch(fresh)
	if !fresh.idleSince.Equal(stamp) || keeperLive(fresh, m.runtimeConfigSnapshot(), time.Now()) {
		t.Fatal("late touch revived expired row")
	}
	turn.Finish(true)
	replacement := book.rows[turn.key]
	replacement.idleSince = stamp.Add(30 * time.Second)
	turn.touch(fresh)
	if !replacement.idleSince.Equal(stamp.Add(30 * time.Second)) {
		t.Fatal("late touch changed replacement")
	}
	turn.touch(replacement)
	if !replacement.idleSince.After(stamp.Add(30 * time.Second)) {
		t.Fatal("the current record did not receive a touch")
	}
}

func TestKeeperPinUsesEffectiveAffinityTTLFloor(t *testing.T) {
	cfg := &internalconfig.Config{Routing: internalconfig.RoutingConfig{SessionAffinityTTL: "10ms"}}
	now := time.Unix(100, 0)
	row := &keeperRow{idleSince: now}
	if !keeperLive(row, cfg, now.Add(500*time.Millisecond)) || keeperLive(row, cfg, now.Add(time.Second)) {
		t.Fatal("keeper expiry did not use the service's one-second TTL floor")
	}
}

// A record lives the cache lifetime its request stated where that outlasts the
// affinity TTL: a 12h Responses conversation stays pinnable for the refresh at
// 41,040 s and the summary at 43,180 s. A retention that is no duration, or
// none, expires with the affinity TTL.
func TestKeeperPinRecordLivesItsStatedLifetime(t *testing.T) {
	idle := time.Unix(100, 0)
	at := func(seconds int) time.Time { return idle.Add(time.Duration(seconds) * time.Second) }
	defaults := &internalconfig.Config{}
	shortAffinity := &internalconfig.Config{Routing: internalconfig.RoutingConfig{SessionAffinityTTL: "1m"}}
	for _, tc := range []struct {
		name      string
		cfg       *internalconfig.Config
		retention string
		live      []int
		expired   []int
	}{
		{"12h under the default affinity TTL", defaults, "12h", []int{3600, 41040, 43180}, []int{43200, 43201}},
		{"no lifetime", defaults, "", []int{3599}, []int{3600, 41040}},
		{"in_memory", defaults, "in_memory", []int{3599}, []int{3600, 41040}},
		{"a negative duration", defaults, "-12h", []int{3599}, []int{3600}},
		// No cap: a long lifetime is one the provider answered, and the table stays bounded.
		{"1000h", defaults, "1000h", []int{43201}, []int{3600000}},
		{"a duration past time.Duration", defaults, "9999999h", []int{3599}, []int{3600}},
		{"5m inside the default affinity TTL", defaults, "5m", []int{3599}, []int{3600}},
		{"Claude 1h over a shorter affinity TTL", shortAffinity, "1h", []int{60, 3420}, []int{3600}},
		{"Claude 5m over a shorter affinity TTL", shortAffinity, "5m", []int{60, 299}, []int{300}},
		{"no lifetime under a shorter affinity TTL", shortAffinity, "", []int{59}, []int{60}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			row := &keeperRow{terms: keeperpin.Terms{Retention: tc.retention}, idleSince: idle}
			for _, seconds := range tc.live {
				if !keeperLive(row, tc.cfg, at(seconds)) {
					t.Errorf("expired at %d s", seconds)
				}
			}
			for _, seconds := range tc.expired {
				if keeperLive(row, tc.cfg, at(seconds)) {
					t.Errorf("live at %d s", seconds)
				}
			}
		})
	}
}

func TestKeeperPinTableReservationsAndRetiredAuthority(t *testing.T) {
	m := NewManager(nil, nil, nil)
	a := keeperTestTurn(m, "caller", "model", "session")
	b := keeperTestTurn(m, "caller", "model", "session")
	ambiguous := keeperTestTurn(m, "caller", "model", "")
	other := keeperTestTurn(m, "different-caller", "model", "session")
	a.Finish(true)
	other.Finish(true)
	a.Pending()
	b.Pending()
	ambiguous.Pending()
	book := &m.keeperAnswers
	a.Finish(false)
	if len(book.pending) != 2 || !b.key.conflicts(ambiguous.key) || other.key.conflicts(ambiguous.key) {
		t.Fatalf("reservation overlap: %d pending", len(book.pending))
	}
	ambiguous.Finish(true)
	if len(book.pending) != 1 || book.rows[a.key] != nil || book.rows[other.key] == nil {
		t.Fatal("ambiguity did not withdraw only the competing caller's row")
	}
	m.SetConfig(&internalconfig.Config{})
	b.Finish(true)
	if len(book.pending) != 0 || len(book.rows) != 0 {
		t.Fatal("retired turn published after configuration turnover")
	}
	fresh := keeperTestTurn(m, "caller", "model", "session")
	fresh.Finish(true)
	if book.rows[fresh.key] == nil || NewManager(nil, nil, nil).keeperAnswers.rows != nil {
		t.Fatal("a fresh manager must start with an empty table")
	}
}

// The billing comparison at final admission is the same for every protocol. No
// answer states an OpenAI key's billing, so on Responses it always admits; were
// one known, a row quoting the other mode would refuse as on Messages.
func TestKeeperBillingComparisonOnAnOpenAIKey(t *testing.T) {
	prior := logging.SetProvimuxAnsweredBy(true)
	SetProvimuxMarkerKey([]byte("keeper-billing-unit-marker-key"))
	t.Cleanup(func() {
		SetProvimuxMarkerKey(nil)
		logging.SetProvimuxAnsweredBy(prior)
	})
	m := NewManager(nil, nil, nil)
	key := &Auth{ID: "openai-key", Provider: "codex", Attributes: map[string]string{
		"auth_kind": "apikey", "api_key": "token-openai", "base_url": "https://api.openai.com/v1"}}
	gen := provimuxBillingGeneration(key)
	if !keeperProtocols[keeperpin.Responses].providers["codex"](key) || gen.marker == "" {
		t.Fatalf("the fixture key is no pinnable OpenAI key: marker %q", gen.marker)
	}
	m.provimuxBilling.entries = map[provimuxBillingKey]provimuxBillingEntry{
		{authID: key.ID, model: "gpt-5.5"}: {gen: gen, mode: "usage_credits"},
	}
	for _, tc := range []struct {
		row, model string
		changed    bool
	}{
		{"included", "gpt-5.5", true},
		{"usage_credits", "gpt-5.5", false},
		{"", "gpt-5.5", false},
		{"included", "gpt-5.4", false},
	} {
		if got := m.keeperBillingChanged(&keeperRow{billing: tc.row}, key, tc.model); got != tc.changed {
			t.Errorf("row %q, model %s: changed = %v, want %v", tc.row, tc.model, got, tc.changed)
		}
	}
}

// The Responses pin vouches for a Codex credential whose sends take plain HTTP
// to the one endpoint its wire proof covers: an OpenAI API key, or a ChatGPT
// login to the Codex backend with its workspace known.
func TestKeeperCodexHTTPVouch(t *testing.T) {
	key := func(change func(*Auth)) *Auth {
		a := &Auth{ID: "key", Provider: "codex", Attributes: map[string]string{
			"auth_kind": "apikey", "api_key": "token-openai", "base_url": "https://api.openai.com/v1"}}
		if change != nil {
			change(a)
		}
		return a
	}
	login := func(change func(*Auth)) *Auth {
		a := &Auth{ID: "login", Provider: "codex", Attributes: map[string]string{"auth_kind": "oauth"},
			Metadata: map[string]any{"type": "codex", "access_token": "token-login", "account_id": "workspace-1"}}
		if change != nil {
			change(a)
		}
		return a
	}
	for name, tc := range map[string]struct {
		auth *Auth
		want bool
	}{
		"an OpenAI key":                       {key(nil), true},
		"a key with a trailing slash":         {key(func(a *Auth) { a.Attributes["base_url"] = "https://api.openai.com/v1/" }), true},
		"a key to a relay":                    {key(func(a *Auth) { a.Attributes["base_url"] = "https://relay.example/v1" }), false},
		"a key to the Codex backend":          {key(func(a *Auth) { a.Attributes["base_url"] = "https://chatgpt.com/backend-api/codex" }), false},
		"a key over websockets":               {key(func(a *Auth) { a.Attributes["websockets"] = "true" }), false},
		"a login":                             {login(nil), true},
		"a login naming its backend":          {login(func(a *Auth) { a.Attributes["base_url"] = "https://chatgpt.com/backend-api/codex/" }), true},
		"a login to a relay":                  {login(func(a *Auth) { a.Attributes["base_url"] = "https://relay.example/backend-api/codex" }), false},
		"a login to OpenAI's API":             {login(func(a *Auth) { a.Attributes["base_url"] = "https://api.openai.com/v1" }), false},
		"a login without a workspace":         {login(func(a *Auth) { delete(a.Metadata, "account_id") }), false},
		"a login with an empty workspace":     {login(func(a *Auth) { a.Metadata["account_id"] = "" }), false},
		"a login with a blank workspace":      {login(func(a *Auth) { a.Metadata["account_id"] = " \t" }), false},
		"a login over SIWC":                   {login(func(a *Auth) { a.Attributes["use_siwc"] = "true" }), false},
		"a login over websockets":             {login(func(a *Auth) { a.Attributes["websockets"] = "true" }), false},
		"a login with websockets in metadata": {login(func(a *Auth) { a.Metadata["websockets"] = true }), false},
		"a login over http-to-websockets":     {login(func(a *Auth) { a.Attributes[AttributeHTTPToWebsockets] = "true" }), false},
		"a login carrying an API key":         {login(func(a *Auth) { a.Attributes["api_key"] = "token-openai" }), false},
	} {
		if got := keeperProtocols[keeperpin.Responses].providers["codex"](tc.auth); got != tc.want {
			t.Errorf("%s: vouch=%v, want %v", name, got, tc.want)
		}
	}
}

// The Responses pin vouches for a Gemini API key whose sends go to Google's own
// Gemini API: no other base URL, and not the Interactions provider's key.
func TestKeeperGeminiAPIKeyVouch(t *testing.T) {
	key := func(change func(*Auth)) *Auth {
		a := &Auth{ID: "gemini-key", Provider: "gemini", Attributes: map[string]string{"auth_kind": "apikey", "api_key": "AIza-fixture"}}
		if change != nil {
			change(a)
		}
		return a
	}
	vouch := keeperProtocols[keeperpin.Responses].providers["gemini"]
	for name, tc := range map[string]struct {
		auth *Auth
		want bool
	}{
		"a Gemini key":                {key(nil), true},
		"a custom header":             {key(func(a *Auth) { a.Attributes["header:X-Example"] = "value" }), false},
		"a project header":            {key(func(a *Auth) { a.Attributes["header:X-Goog-User-Project"] = "project" }), false},
		"an API key header":           {key(func(a *Auth) { a.Attributes["header:X-Goog-Api-Key"] = "other" }), false},
		"an authorization header":     {key(func(a *Auth) { a.Attributes["header:Authorization"] = "Bearer other" }), false},
		"a key without a kind":        {key(func(a *Auth) { delete(a.Attributes, "auth_kind") }), true},
		"a key naming Google's API":   {key(func(a *Auth) { a.Attributes["base_url"] = "https://generativelanguage.googleapis.com/" }), true},
		"a key to a relay":            {key(func(a *Auth) { a.Attributes["base_url"] = "https://relay.example" }), false},
		"a key to Google over http":   {key(func(a *Auth) { a.Attributes["base_url"] = "http://generativelanguage.googleapis.com" }), false},
		"a key to a versioned path":   {key(func(a *Auth) { a.Attributes["base_url"] = "https://generativelanguage.googleapis.com/v1beta" }), false},
		"a key to Vertex":             {key(func(a *Auth) { a.Attributes["base_url"] = "https://aiplatform.googleapis.com" }), false},
		"an empty key":                {key(func(a *Auth) { a.Attributes["api_key"] = " " }), false},
		"a login":                     {key(func(a *Auth) { a.Attributes["auth_kind"] = "oauth" }), false},
		"an Interactions key":         {key(func(a *Auth) { a.Provider = "gemini-interactions" }), false},
		"an Antigravity credential":   {key(func(a *Auth) { a.Provider = "antigravity" }), false},
		"a Gemini key in other cases": {key(func(a *Auth) { a.Provider = " Gemini " }), true},
	} {
		if got := vouch(tc.auth); got != tc.want {
			t.Errorf("%s: vouch=%v, want %v", name, got, tc.want)
		}
	}
}

// A credential is pinnable only to its own provider, on a protocol that pins
// that provider: a Gemini key on Responses to Gemini, never to Codex, and
// never on Messages; an Interactions key to nothing.
func TestKeeperPinnableNamesOneProvider(t *testing.T) {
	hooks := &provimuxEntryHooks{vouch: func(*Auth) bool { return true }}
	gemini := &Auth{ID: "gemini-key", Provider: "gemini", Attributes: map[string]string{"auth_kind": "apikey", "api_key": "AIza-fixture"}}
	codex := &Auth{ID: "openai-key", Provider: "codex", Attributes: map[string]string{
		"auth_kind": "apikey", "api_key": "token-openai", "base_url": "https://api.openai.com/v1"}}
	interactions := &Auth{ID: "interactions-key", Provider: "gemini-interactions", Attributes: map[string]string{"auth_kind": "apikey", "api_key": "AIza-fixture"}}
	responses, messages := keeperProtocols[keeperpin.Responses], keeperProtocols[keeperpin.Messages]
	for name, tc := range map[string]struct {
		protocol keeperProtocol
		provider string
		auth     *Auth
		want     bool
	}{
		"a Gemini key to Gemini":           {responses, "gemini", gemini, true},
		"a Gemini key to Codex":            {responses, "codex", gemini, false},
		"an OpenAI key to Codex":           {responses, "codex", codex, true},
		"an OpenAI key to Gemini":          {responses, "gemini", codex, false},
		"a Gemini key on Messages":         {messages, "gemini", gemini, false},
		"an Interactions key to Gemini":    {responses, "gemini", interactions, false},
		"an Interactions key to its own":   {responses, "gemini-interactions", interactions, false},
		"no credential":                    {responses, "gemini", nil, false},
		"a Gemini key a plugin vouches no": {responses, "gemini", gemini, false},
	} {
		entry := hooks
		if name == "a Gemini key a plugin vouches no" {
			entry = &provimuxEntryHooks{vouch: func(*Auth) bool { return false }}
		}
		if got := keeperPinnable(entry, tc.protocol, tc.provider, tc.auth); got != tc.want {
			t.Errorf("%s: pinnable=%v, want %v", name, got, tc.want)
		}
	}
}

// Each term the wire states is compared: an OpenRouter session or a cache key
// that changed since the ordinary answer names another cache.
func TestKeeperQuoteMatchesEveryTerm(t *testing.T) {
	quote := keeperpin.Quote{Marker: "a.fixture", Entry: "openrouter/vendor/model"}
	terms := keeperpin.Terms{Key: "key", SessionID: "session"}
	row := &keeperRow{winner: KeeperWinner{Marker: quote.Marker, Entry: quote.Entry}, terms: terms}
	protocol := keeperProtocols[keeperpin.Responses]
	if !keeperQuoteMatches(protocol, row, quote, terms) {
		t.Fatal("refused the ordinary answer's own terms")
	}
	for name, changed := range map[string]keeperpin.Terms{
		"session":    {Key: "key", SessionID: "other"},
		"no session": {Key: "key"},
		"key":        {Key: "other", SessionID: "session"},
		"tier":       {Key: "key", SessionID: "session", Tier: "flex"},
		"scope":      {Key: "key", SessionID: "session", Scope: "global"},
		"retention":  {Key: "key", SessionID: "session", Retention: "12h"},
	} {
		if keeperQuoteMatches(protocol, row, quote, changed) {
			t.Errorf("accepted a changed %s", name)
		}
	}
}
