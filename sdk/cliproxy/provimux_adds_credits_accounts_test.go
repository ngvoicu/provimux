package cliproxy

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strings"
	"sync"
	"testing"

	moejson "github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// The account the bearer bills to (prices-and-cache.md 5.2, "On usage credits"), on the real gateway with two Claude
// logins, A and B, each with Claude Code's fingerprint, and a configured Claude key whose token is A's:
//   - the configured key with A's token follows A, and A follows it (one bearer, one account), while B keeps its own;
//   - the request whose answer first says credits went out with the hour; A's answer within the plan brings it back;
//   - a count_tokens answer counts like any other;
//   - A's file with a replaced token starts unknown (the hour), while the key keeps the old token's state;
//   - adds equals the wire: before every request, contract 2 (include=entries) and model-routes state the same adds on
//     every row of the account. An ordinary turn carries the 1-hour ttl exactly when that says {"cache.retention":"1h"},
//     and breakpoints with no ttl at all when it says {}.
//
// Streamed and not. TestProvimuxCreditsPerAccount is the owner's acceptance case on claude-fable-5-2.
func TestProvimuxCreditsByBearer(t *testing.T) {
	for _, stream := range []bool{false, true} {
		name := "not streamed"
		if stream {
			name = "streamed"
		}
		t.Run(name, func(t *testing.T) { provimuxCreditsByBearer(t, stream) })
	}
}

// creditsAccount is one Claude account of the test: its auth, its marker, the models it serves and its token on the wire.
type creditsAccount struct {
	name, model, token, marker string
	models                     []string
	auth                       *coreauth.Auth
}

// creditsSent is one model request as the upstream received it.
type creditsSent struct {
	authorization string
	body          string
}

const (
	creditsSharedModel = "provimux-test-credits-shared"
	creditsKeyModel    = "provimux-test-credits-key"
)

func provimuxCreditsByBearer(t *testing.T, stream bool) {
	// The executor keeps the credits state per bearer for the life of the process: tokens of this run only.
	nonceBytes := make([]byte, 6)
	if _, err := rand.Read(nonceBytes); err != nil {
		t.Fatal(err)
	}
	nonce := hex.EncodeToString(nonceBytes)
	tokenOf := func(name string) string { return "sk-ant-oat01-provimux-test-credits-" + name + "-" + nonce }
	// A configured key whose token is A's: the same bearer, so the same account (a Claude OAuth token takes Claude
	// Code's fingerprint as a key too).
	h := newSentHarness(t, "api-keys:\n  claude:\n    - name: provimux-test-credits\n      models:\n        - name: claude-sonnet-5\n          alias: "+
		creditsKeyModel+"\n      keys:\n        - api-key: "+tokenOf("a")+"\n")
	far := sentFar()
	login := func(name, org, account string) *creditsAccount {
		file := "provimux-test-credits-" + name + "-" + nonce + ".json"
		model := "provimux-test-credits-" + name
		auth := h.register(&coreauth.Auth{ID: file, FileName: file, Provider: "claude", Status: coreauth.StatusActive,
			Attributes: map[string]string{"auth_kind": "oauth", "path": "/provimux-test/auths/" + file, "source": "/provimux-test/auths/" + file},
			Metadata: map[string]any{"type": "claude", "access_token": tokenOf(name), "expired": far,
				"organization_uuid": org, "account_uuid": account}}, model, creditsSharedModel)
		marker := auth.ProvimuxAccountMarker()
		if marker == "" {
			t.Fatalf("fixture: login %s has no marker", name)
		}
		return &creditsAccount{name: name, model: model, token: tokenOf(name), marker: marker, models: []string{model, creditsSharedModel}, auth: auth}
	}
	a := login("a", "0a0a0a0a-0b0b-4c0c-8d0d-0e0e0e0e0e0e", "1a1a1a1a-1b1b-4c1c-8d1d-1e1e1e1e1e1e")
	b := login("b", "2a2a2a2a-2b2b-4c2c-8d2d-2e2e2e2e2e2e", "3a3a3a3a-3b3b-4c3c-8d3d-3e3e3e3e3e3e")
	keyAuth := sentKeyFor(t, h, creditsKeyModel)
	if keyAuth.Attributes["api_key"] != a.token || keyAuth.ID == a.auth.ID {
		t.Fatalf("fixture: the configured key %s does not carry A's token", keyAuth.ID)
	}
	// The account profile a configured OAuth token would fetch from Anthropic first: A's, held already.
	keyAuth = keyAuth.Clone()
	if keyAuth.Metadata == nil {
		keyAuth.Metadata = map[string]any{}
	}
	keyAuth.Metadata["organization_uuid"] = a.auth.Metadata["organization_uuid"]
	keyAuth.Metadata["account_uuid"] = a.auth.Metadata["account_uuid"]
	keyAuth, errKey := h.service.coreManager.Update(t.Context(), keyAuth)
	if errKey != nil {
		t.Fatal(errKey)
	}
	key := &creditsAccount{name: "the key with A's token", model: creditsKeyModel, token: a.token, marker: keyAuth.ProvimuxAccountMarker(),
		models: []string{creditsKeyModel}, auth: keyAuth}
	if key.marker == "" {
		t.Fatal("fixture: the configured key has no marker")
	}

	// The upstream: what each request carried, and the headers its answer gets (per token, set before each request).
	// count_tokens is answered here (the stand-in serves messages only), with the same headers.
	var mu sync.Mutex
	var sent []creditsSent
	var counted int
	answers := map[string]map[string]string{}
	reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		authorization := r.Header.Get("Authorization")
		if authorization == "" {
			authorization = r.Header.Get("X-Api-Key")
		}
		mu.Lock()
		var answer map[string]string
		for token, headers := range answers {
			if strings.Contains(authorization, token) {
				answer = headers
			}
		}
		countTokens := strings.HasSuffix(r.URL.Path, "/v1/messages/count_tokens")
		if countTokens {
			counted++
		} else if strings.HasSuffix(r.URL.Path, "/v1/messages") {
			sent = append(sent, creditsSent{authorization: authorization, body: string(body)})
		}
		mu.Unlock()
		var response *http.Response
		var err error
		if countTokens {
			response = &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"application/json"}},
				Body: io.NopCloser(strings.NewReader(`{"input_tokens":8}`)), Request: r}
		} else {
			response, err = h.stand.RoundTrip(r)
		}
		if err == nil && response != nil {
			for k, v := range answer {
				response.Header.Set(k, v)
			}
		}
		return response, err
	}))

	// stated reads what both lists state for account now: every row of the account in protocol-3 GET /v1/models and
	// in model-routes must state the same adds.
	stated := func(account *creditsAccount) map[string]string {
		t.Helper()
		var entries struct {
			Data []struct {
				ID       string `json:"id"`
				Accounts []struct {
					Forecast *struct {
						Account string             `json:"account"`
						Adds    *map[string]string `json:"adds"`
					} `json:"forecast"`
				} `json:"accounts"`
			} `json:"data"`
		}
		if err := moejson.Unmarshal(reviewGetV3(t, h, "/v1/models", sentClientKey), &entries); err != nil {
			t.Fatal(err)
		}
		var routes struct {
			Models []struct {
				ID     string `json:"id"`
				Routes []struct {
					Account *string            `json:"account"`
					Adds    *map[string]string `json:"adds"`
				} `json:"routes"`
			} `json:"models"`
		}
		if err := moejson.Unmarshal(reviewGet(t, h, "/v8/management/provimux/model-routes", namesManagementKey), &routes); err != nil {
			t.Fatal(err)
		}
		seen := map[string]string{} // "list model" -> adds
		for _, m := range entries.Data {
			for _, row := range m.Accounts {
				if row.Forecast == nil || row.Forecast.Account != account.marker {
					continue
				}
				if row.Forecast.Adds == nil {
					t.Fatalf("protocol-3 models: the row of %s under %s has no adds", account.name, m.ID)
				}
				seen["protocol-3 "+m.ID] = creditsAddsString(*row.Forecast.Adds)
			}
		}
		for _, m := range routes.Models {
			for _, row := range m.Routes {
				if row.Account == nil || *row.Account != account.marker {
					continue
				}
				if row.Adds == nil {
					t.Fatalf("model-routes: the route of %s under %s has no adds", account.name, m.ID)
				}
				seen["model-routes "+m.ID] = creditsAddsString(*row.Adds)
			}
		}
		for _, list := range []string{"protocol-3", "model-routes"} {
			for _, model := range account.models {
				if _, ok := seen[list+" "+model]; !ok {
					t.Fatalf("%s: no row of %s under %s (%v)", list, account.name, model, seen)
				}
			}
		}
		var first string
		for _, adds := range seen {
			if first == "" {
				first = adds
			}
			if adds != first {
				t.Fatalf("the lists state two adds for %s: %v", account.name, seen)
			}
		}
		var adds map[string]string
		if err := moejson.Unmarshal([]byte(first), &adds); err != nil {
			t.Fatal(err)
		}
		return adds
	}

	// turn sends one ordinary request on account, whose answer carries answer's headers, and returns the upstream body.
	// It checks that exactly one model request went out, signed by that account's token, and that the answer names
	// that account.
	const ordinary = `"messages":[{"role":"user","content":"provimux-test question"}]`
	const longer = `"system":"provimux-test system","tools":[{"name":"provimux_test_tool","description":"provimux-test tool","input_schema":{"type":"object"}}],` +
		`"messages":[{"role":"user","content":"provimux-test question"},{"role":"assistant","content":"provimux-test answer"},{"role":"user","content":"provimux-test again"}]`
	turn := func(account *creditsAccount, answer map[string]string, fields string) string {
		t.Helper()
		mu.Lock()
		sent = nil
		answers = map[string]map[string]string{account.token: answer}
		mu.Unlock()
		got := h.post("/v1/messages", fmt.Sprintf(`{"model":%q,"stream":%t,"max_tokens":20,%s}`, account.model, stream, fields), nil)
		mu.Lock()
		defer mu.Unlock()
		if got.status != http.StatusOK || len(sent) != 1 {
			t.Fatalf("%s: HTTP %d, %d model requests upstream: %s", account.name, got.status, len(sent), got.body)
		}
		if !strings.Contains(sent[0].authorization, account.token) {
			t.Fatalf("%s: the request went out signed by another credential", account.name)
		}
		// A and the key send one token: the key's route is the one that sends its alias's model.
		if viaKey := strings.Contains(sent[0].body, `"model":"claude-sonnet-5"`); viaKey != (account == key) {
			t.Fatalf("%s: the request went out by another route: %s", account.name, sent[0].body)
		}
		if marker := got.get(logging.ProvimuxAccountHeader); marker != account.marker {
			t.Fatalf("%s: X-Provimux-Account %q, want %q", account.name, marker, account.marker)
		}
		return sent[0].body
	}

	// ordinaryTurn is two ordinary turns on account (a short one, then one with a system prompt, a tool and three
	// messages), each answered with answer and checked against what the lists state for that account right before it:
	// the hour on every breakpoint exactly when adds says {"cache.retention":"1h"}; otherwise breakpoints that carry
	// no ttl at all. It returns whether the first had the hour (the second already follows the first's answer).
	ordinaryTurn := func(step string, account *creditsAccount, answer map[string]string) bool {
		t.Helper()
		var first bool
		for i, fields := range []string{ordinary, longer} {
			adds := stated(account)
			wire := turn(account, answer, fields)
			points := creditsBreakpoints(t, wire)
			if len(points) == 0 {
				t.Fatalf("%s, %s: no cache breakpoint: %s", step, account.name, wire)
			}
			hour := strings.Contains(wire, `"ttl":"1h"`)
			if i == 0 {
				first = hour
			}
			switch {
			case adds["cache.retention"] == "1h" && len(adds) == 1:
				for i, point := range points {
					if point != "1h" {
						t.Fatalf("%s: adds states %v for %s, breakpoint %d of %d carries %q: %s", step, adds, account.name, i, len(points), point, wire)
					}
				}
			case adds["cache.retention"] == "5m" && len(adds) == 1:
				if strings.Contains(wire, `"ttl"`) {
					t.Fatalf("%s: adds states %v for %s; want bare ephemeral breakpoints (the 5-minute default), sent %s", step, adds, account.name, wire)
				}
			default:
				t.Fatalf("%s: adds %v for %s", step, adds, account.name)
			}
		}
		return first
	}
	wantStated := func(step string, hour bool, accounts ...*creditsAccount) {
		t.Helper()
		for _, account := range accounts {
			adds := stated(account)
			want := map[string]string{"cache.retention": "5m"}
			if hour {
				want["cache.retention"] = "1h"
			}
			if creditsAddsString(adds) != creditsAddsString(want) {
				t.Fatalf("%s: %s's adds %v, want %v", step, account.name, adds, want)
			}
		}
	}
	countTokens := func(account *creditsAccount, answer map[string]string) {
		t.Helper()
		mu.Lock()
		counted = 0
		answers = map[string]map[string]string{account.token: answer}
		mu.Unlock()
		got := h.post("/v1/messages/count_tokens", fmt.Sprintf(`{"model":%q,"messages":[{"role":"user","content":"provimux-test question"}]}`, account.model), nil)
		mu.Lock()
		defer mu.Unlock()
		if got.status != http.StatusOK || counted != 1 || !strings.Contains(got.body, "8") {
			t.Fatalf("count_tokens on %s: HTTP %d, %d upstream: %s", account.name, got.status, counted, got.body)
		}
	}

	// Before any answer: every account, the hour.
	wantStated("before any answer", true, a, b, key)
	// B answers within the plan; A's first answer says credits. That request of A's went out with the hour.
	if !ordinaryTurn("B, within the plan", b, provimuxWithinPlanHeaders) {
		t.Fatal("B, within the plan: no 1-hour ttl")
	}
	if !ordinaryTurn("A, the request whose answer first says credits", a, provimuxOnCreditsHeaders) {
		t.Fatal("A's request whose answer first said credits went out without the hour: it was sent before that answer")
	}
	// From the next request on, A is on credits, and so is the key with A's token; B is not.
	wantStated("after A's answer on credits", false, a, key)
	wantStated("after A's answer on credits", true, b)
	if ordinaryTurn("A on credits", a, provimuxOnCreditsHeaders) {
		t.Fatal("A on credits: the next ordinary turn carries the 1-hour ttl")
	}
	if ordinaryTurn("the key with A's token, A on credits", key, provimuxOnCreditsHeaders) {
		t.Fatal("the configured key with A's token: its ordinary turn carries the 1-hour ttl while A's account is on credits")
	}
	if !ordinaryTurn("B while A is on credits", b, provimuxWithinPlanHeaders) {
		t.Fatal("B while A is on credits: B's ordinary turn lost the hour")
	}
	wantStated("A on credits, B within the plan", false, a, key)
	wantStated("A on credits, B within the plan", true, b)

	// A's answer is within the plan again: that request still went out without the hour; the next has it, on A and on
	// the key with A's token.
	if ordinaryTurn("A, the request whose answer is within the plan again", a, provimuxWithinPlanHeaders) {
		t.Fatal("A's request whose answer was back within the plan carried the hour: it was sent while A was on credits")
	}
	wantStated("A back within the plan", true, a, b, key)
	if !ordinaryTurn("A back within the plan", a, provimuxWithinPlanHeaders) {
		t.Fatal("A back within the plan: no 1-hour ttl")
	}
	if !ordinaryTurn("the key with A's token, A back within the plan", key, provimuxWithinPlanHeaders) {
		t.Fatal("the key with A's token, A back within the plan: no 1-hour ttl")
	}

	// A count_tokens answer counts: on credits, then within the plan again.
	countTokens(a, provimuxOnCreditsHeaders)
	wantStated("after A's count_tokens answer on credits", false, a, key)
	wantStated("after A's count_tokens answer on credits", true, b)
	if ordinaryTurn("A after a count_tokens answer on credits", a, provimuxOnCreditsHeaders) {
		t.Fatal("A after a count_tokens answer on credits: the next ordinary turn carries the 1-hour ttl")
	}
	countTokens(a, provimuxWithinPlanHeaders)
	wantStated("after A's count_tokens answer within the plan", true, a, key)
	if !ordinaryTurn("A after a count_tokens answer within the plan", a, provimuxOnCreditsHeaders) {
		t.Fatal("A after a count_tokens answer within the plan: no 1-hour ttl")
	}

	// A is on credits again (that answer). A new token under A's file is another bearer: unknown, so the hour, while
	// the key keeps the old token's state.
	wantStated("A on credits again", false, a, key)
	replaced := a.auth.Clone()
	replaced.Metadata["access_token"] = tokenOf("a-replaced")
	updated, err := h.service.coreManager.Update(t.Context(), replaced)
	if err != nil {
		t.Fatal(err)
	}
	a.auth, a.token = updated, tokenOf("a-replaced")
	wantStated("A with a replaced token", true, a)
	wantStated("A with a replaced token", false, key)
	if !ordinaryTurn("A with a replaced token, its first request", a, provimuxOnCreditsHeaders) {
		t.Fatal("A with a replaced token: its first request inherited the old token's credits")
	}
	wantStated("A's replaced token after its own answer on credits", false, a, key)
}

// creditsAddsString is adds in one canonical form, for comparison.
func creditsAddsString(adds map[string]string) string {
	keys := make([]string, 0, len(adds))
	for k := range adds {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, fmt.Sprintf("%q:%q", k, adds[k]))
	}
	return "{" + strings.Join(parts, ",") + "}"
}

// creditsBreakpoints lists the ttl ("" for none) of each cache breakpoint of wire, in Anthropic's evaluation order:
// tools, system, messages.
func creditsBreakpoints(t *testing.T, wire string) []string {
	t.Helper()
	var body struct {
		Tools    []map[string]any `json:"tools"`
		System   any              `json:"system"`
		Messages []struct {
			Content any `json:"content"`
		} `json:"messages"`
	}
	if err := moejson.Unmarshal([]byte(wire), &body); err != nil {
		t.Fatal(err)
	}
	var out []string
	add := func(item map[string]any) {
		cc, _ := item["cache_control"].(map[string]any)
		if cc == nil {
			return
		}
		ttl, _ := cc["ttl"].(string)
		out = append(out, ttl)
	}
	for _, tool := range body.Tools {
		add(tool)
	}
	if blocks, ok := body.System.([]any); ok {
		for _, block := range blocks {
			if item, ok := block.(map[string]any); ok {
				add(item)
			}
		}
	}
	for _, message := range body.Messages {
		blocks, _ := message.Content.([]any)
		for _, block := range blocks {
			if item, ok := block.(map[string]any); ok {
				add(item)
			}
		}
	}
	return out
}
