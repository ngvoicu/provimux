package cliproxy

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"sync"
	"testing"

	moejson "github.com/MoeForge/moego/json"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// The owner's acceptance case for Claude usage credits (prices-and-cache.md 5.2, "On usage credits"): Claude Fable 5.2
// (claude-fable-5-2) on two Claude logins, A and B, each with Claude Code's fingerprint, on the real gateway, streamed
// and not:
//
//  1. within the plan, A's ordinary turns carry the 1-hour ttl;
//  2. after an answer where Anthropic confirms paid credits (unified "rejected" with overage "allowed" or
//     "allowed_warning"), A's next ordinary turn carries no added hour (the request whose answer said so went out with
//     the hour: it was sent before that answer);
//  3. a refusal that confirms neither (429 with: unified "rejected" and no overage status, "rejected"/"rejected", Issue
//     #5915's org_spend_cap_reached, an unknown unified status, no rate-limit headers at all) keeps the last known
//     state, on credits and within the plan;
//  4. after an answer confirming included usage again (unified "allowed" or "allowed_warning"), the next turn has the
//     hour back.
//
// B keeps its own state throughout (within the plan while A is on credits; then on credits while A is within it).
//
// Then the review's credential override: A on credits, A's configuration sets an Authorization header with B's token.
// That route takes no part in the feature: it gets the hour as before the change, listed and sent, and B's answer
// confirming credits through it changes neither A's state nor B's. Without the header, A's own state (credits) is back.
// Before every request both gateway listings (include=entries and model-routes) are read for A and for B: they must
// agree with each other and with the state the answers so far confirmed, and the upstream body of that request must
// carry what the requesting account's listing states: the hour on every cache breakpoint for {"cache.retention":"1h"},
// no ttl on any for {}. Every step is written to the file PROVIMUX_CREDITS_CAPTURES names, when set: the listings, the
// upstream body's cache_control entries, the answer fed back. Nothing leaves the test.
func TestProvimuxCreditsPerAccount(t *testing.T) {
	var captures strings.Builder
	captures.WriteString("# Claude usage credits: acceptance captures (claude-fable-5-2, logins A and B)\n\n" +
		"Written by `TestProvimuxCreditsPerAccount` (`sdk/cliproxy/provimux_credits_fable_acceptance_test.go`). One section per\n" +
		"request: what both listings stated for A and B right before it, the cache_control entries of the body the upstream\n" +
		"received (Anthropic's evaluation order: tools, system, messages), and the answer the test fed back. `adds` `{\"cache.retention\":\"1h\"}`\n" +
		"means Provimux adds the hour; `{}` means it adds none (the 5-minute default).\n")
	for _, stream := range []bool{false, true} {
		name := "not streamed"
		if stream {
			name = "streamed"
		}
		t.Run(name, func(t *testing.T) { provimuxCreditsFable(t, stream, name, &captures) })
	}
	if path := os.Getenv("PROVIMUX_CREDITS_CAPTURES"); path != "" {
		if err := os.WriteFile(path, []byte(captures.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

const fableModel = "claude-fable-5-2"

// Answers in the shape Anthropic sends them.
var (
	fableCreditsWarning = map[string]string{"Anthropic-Ratelimit-Unified-Status": "rejected", "Anthropic-Ratelimit-Unified-Overage-Status": "allowed_warning",
		"Anthropic-Ratelimit-Unified-Representative-Claim": "seven_day", "Anthropic-Ratelimit-Unified-Overage-Utilization": "0.91"}
	fableWithinPlanWarning = map[string]string{"Anthropic-Ratelimit-Unified-Status": "allowed_warning", "Anthropic-Ratelimit-Unified-Overage-Status": "allowed",
		"Anthropic-Ratelimit-Unified-Representative-Claim": "five_hour", "Anthropic-Ratelimit-Unified-5h-Utilization": "0.93"}
	// The refusals: none confirms credits or the plan.
	fableRefusals = []struct {
		name    string
		headers map[string]string
	}{
		{"429, unified rejected, no overage status", map[string]string{"Anthropic-Ratelimit-Unified-Status": "rejected",
			"Anthropic-Ratelimit-Unified-Representative-Claim": "five_hour", "Anthropic-Ratelimit-Unified-5h-Status": "rejected", "Retry-After": "3600"}},
		{"429, unified rejected, overage rejected", map[string]string{"Anthropic-Ratelimit-Unified-Status": "rejected", "Anthropic-Ratelimit-Unified-Overage-Status": "rejected"}},
		{"429, Issue #5915: overage rejected, org_spend_cap_reached", map[string]string{
			"Anthropic-Ratelimit-Unified-Status":                  "rejected",
			"Anthropic-Ratelimit-Unified-Representative-Claim":    "seven_day_overage_included",
			"Anthropic-Ratelimit-Unified-7d-Status":               "allowed",
			"Anthropic-Ratelimit-Unified-7d-Utilization":          "0.69",
			"Anthropic-Ratelimit-Unified-5h-Utilization":          "0.00",
			"Anthropic-Ratelimit-Unified-7d_oi-Status":            "rejected",
			"Anthropic-Ratelimit-Unified-7d_oi-Utilization":       "1.02",
			"Anthropic-Ratelimit-Unified-Overage-Status":          "rejected",
			"Anthropic-Ratelimit-Unified-Overage-Disabled-Reason": "org_spend_cap_reached",
			"Retry-After": "121180",
		}},
		{"429, an unknown unified status", map[string]string{"Anthropic-Ratelimit-Unified-Status": "throttled", "Anthropic-Ratelimit-Unified-Overage-Status": "allowed"}},
		{"429, no rate-limit headers", map[string]string{}},
	}
)

// fableAccount is one login of the acceptance case: its auth, marker, model name, token, and the state the answers so
// far confirmed (hour: unknown or within the plan).
type fableAccount struct {
	name, model, token, marker string
	auth                       *coreauth.Auth
	hour                       bool
	// signs is the token the route sends; overridden, that the account's configuration sets the credential header.
	signs      string
	overridden bool
}

func provimuxCreditsFable(t *testing.T, stream bool, mode string, captures *strings.Builder) {
	// The executor keeps the state per bearer for the life of the process: tokens of this run only. Cooling and retries
	// off, so a refusal is one upstream request and leaves the route usable.
	nonceBytes := make([]byte, 6)
	if _, err := rand.Read(nonceBytes); err != nil {
		t.Fatal(err)
	}
	nonce := hex.EncodeToString(nonceBytes)
	h := newSentHarness(t, "disable-cooling: true\nrequest-retry: 0\n")
	far := sentFar()
	login := func(name, org, account string) *fableAccount {
		file := "provimux-test-fable-" + strings.ToLower(name) + "-" + nonce + ".json"
		prefix := "provimux-test-" + strings.ToLower(name)
		token := "sk-ant-oat01-provimux-test-fable-" + strings.ToLower(name) + "-" + nonce
		// Both logins serve claude-fable-5-2; each under its own prefix, so a request names the login it goes to.
		auth := h.register(&coreauth.Auth{ID: file, FileName: file, Provider: "claude", Prefix: prefix, Status: coreauth.StatusActive,
			Attributes: map[string]string{"auth_kind": "oauth", "path": "/provimux-test/auths/" + file, "source": "/provimux-test/auths/" + file},
			Metadata: map[string]any{"type": "claude", "access_token": token, "expired": far,
				"organization_uuid": org, "account_uuid": account}}, prefix+"/"+fableModel)
		marker := auth.ProvimuxAccountMarker()
		if marker == "" {
			t.Fatalf("fixture: login %s has no marker", name)
		}
		return &fableAccount{name: name, model: prefix + "/" + fableModel, token: token, marker: marker, auth: auth, hour: true, signs: token}
	}
	a := login("A", "4a4a4a4a-4b4b-4c4c-8d4d-4e4e4e4e4e4e", "5a5a5a5a-5b5b-4c5c-8d5d-5e5e5e5e5e5e")
	b := login("B", "6a6a6a6a-6b6b-4c6c-8d6d-6e6e6e6e6e6e", "7a7a7a7a-7b7b-4c7c-8d7d-7e7e7e7e7e7e")
	accounts := []*fableAccount{a, b}

	// The upstream: what each request carried; the answer (status and headers) the test feeds back.
	var mu sync.Mutex
	var sent []creditsSent
	var answerStatus int
	var answerHeaders map[string]string
	reviewSet(h, reviewRT(func(r *http.Request) (*http.Response, error) {
		body, _ := io.ReadAll(r.Body)
		_ = r.Body.Close()
		r.Body = io.NopCloser(strings.NewReader(string(body)))
		authorization := r.Header.Get("Authorization")
		if authorization == "" {
			authorization = r.Header.Get("X-Api-Key")
		}
		mu.Lock()
		if strings.HasSuffix(r.URL.Path, "/v1/messages") {
			sent = append(sent, creditsSent{authorization: authorization, body: string(body)})
		}
		status, headers := answerStatus, answerHeaders
		mu.Unlock()
		var response *http.Response
		var err error
		if status == http.StatusTooManyRequests {
			response = &http.Response{StatusCode: status, Header: http.Header{"Content-Type": {"application/json"}}, Request: r,
				Body: io.NopCloser(strings.NewReader(`{"type":"error","error":{"type":"rate_limit_error","message":"provimux-test refusal"}}`))}
		} else {
			response, err = h.stand.RoundTrip(r)
		}
		if err == nil && response != nil {
			for k, v := range headers {
				response.Header.Set(k, v)
			}
		}
		return response, err
	}))

	// listed reads both listings for account: every row of it in protocol-3 GET /v1/models and model-routes, by list and model.
	// They must all state the same adds, which is returned with the rows for the captures.
	listed := func(account *fableAccount) (map[string]string, []string) {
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
		var rows []string
		inEntries, inRoutes := false, false
		var first string
		note := func(list, model string, adds *map[string]string) {
			if adds == nil {
				t.Fatalf("%s: the row of %s under %s has no adds", list, account.name, model)
			}
			s := creditsAddsString(*adds)
			rows = append(rows, fmt.Sprintf("%s `%s`: adds `%s`", list, model, s))
			if first == "" {
				first = s
			} else if s != first {
				t.Fatalf("the listings state two adds for %s: %v", account.name, rows)
			}
		}
		for _, m := range entries.Data {
			for _, row := range m.Accounts {
				if row.Forecast != nil && row.Forecast.Account == account.marker {
					note("protocol-3", m.ID, row.Forecast.Adds)
					inEntries = inEntries || m.ID == account.model
				}
			}
		}
		for _, m := range routes.Models {
			for _, row := range m.Routes {
				if row.Account != nil && *row.Account == account.marker {
					note("model-routes", m.ID, row.Adds)
					inRoutes = inRoutes || m.ID == account.model
				}
			}
		}
		if !inEntries || !inRoutes {
			t.Fatalf("%s under %s: in protocol-3 %v, in model-routes %v (%v)", account.name, account.model, inEntries, inRoutes, rows)
		}
		var adds map[string]string
		if err := moejson.Unmarshal([]byte(first), &adds); err != nil {
			t.Fatal(err)
		}
		return adds, rows
	}

	const body = `"system":"provimux-test system","tools":[{"name":"provimux_test_tool","description":"provimux-test tool","input_schema":{"type":"object"}}],` +
		`"messages":[{"role":"user","content":"provimux-test question"},{"role":"assistant","content":"provimux-test answer"},{"role":"user","content":"provimux-test again"}]`
	n := 0
	fmt.Fprintf(captures, "\n## %s\n", mode)

	// step sends one ordinary turn on account with answer fed back (status 200 or 429). Before it, both listings for A
	// and B must state each one's confirmed state (the hour on an overridden route, as before the change); the body
	// must carry what account's listing states. After it, the account's state follows the answer when the answer
	// confirms credits or the plan, else stays; an answer through an overridden route changes no state.
	step := func(what string, account *fableAccount, status int, answer map[string]string) {
		t.Helper()
		n++
		fmt.Fprintf(captures, "\n### %d. %s (%s)\n\n", n, what, mode)
		var addsOf map[string]string
		for _, acc := range accounts {
			adds, rows := listed(acc)
			want := map[string]string{"cache.retention": "5m"}
			if acc.hour || acc.overridden {
				want["cache.retention"] = "1h"
			}
			fmt.Fprintf(captures, "- listings for %s before the request:\n", acc.name)
			for _, row := range rows {
				fmt.Fprintf(captures, "  - %s\n", row)
			}
			if creditsAddsString(adds) != creditsAddsString(want) {
				t.Fatalf("step %d %s: the listings state %v for %s, the confirmed state wants %v", n, what, adds, acc.name, want)
			}
			if acc == account {
				addsOf = adds
			}
		}
		mu.Lock()
		sent, answerStatus, answerHeaders = nil, status, answer
		mu.Unlock()
		got := h.post("/v1/messages", fmt.Sprintf(`{"model":%q,"stream":%t,"max_tokens":20,%s}`, account.model, stream, body), nil)
		mu.Lock()
		requests := append([]creditsSent(nil), sent...)
		mu.Unlock()
		if len(requests) != 1 {
			t.Fatalf("step %d %s: %d upstream requests (HTTP %d %s)", n, what, len(requests), got.status, got.body)
		}
		wire := requests[0].body
		signer := map[string]string{a.token: "A", b.token: "B"}[account.signs]
		fmt.Fprintf(captures, "- request: `POST /v1/messages`, model `%s`, stream %v, route %s, credential header overridden: %v, signed by %s's token: %v\n",
			account.model, stream, account.name, account.overridden, signer, strings.Contains(requests[0].authorization, account.signs))
		fmt.Fprintf(captures, "- upstream body's cache_control entries:\n")
		for _, entry := range fableCacheControls(t, wire) {
			fmt.Fprintf(captures, "  - %s\n", entry)
		}
		fmt.Fprintf(captures, "- answer fed back: HTTP %d, headers: %s\n", status, fableHeaders(answer))
		fmt.Fprintf(captures, "- the gateway's answer to the client: HTTP %d\n", got.status)

		if !strings.Contains(requests[0].authorization, account.signs) {
			t.Fatalf("step %d %s: not signed by %s's token", n, what, signer)
		}
		if !strings.Contains(wire, `"model":"`+fableModel+`"`) {
			t.Fatalf("step %d %s: upstream model is not %s: %s", n, what, fableModel, wire)
		}
		if status == http.StatusOK {
			if got.status != http.StatusOK {
				t.Fatalf("step %d %s: HTTP %d %s", n, what, got.status, got.body)
			}
			if marker := got.get(logging.ProvimuxAccountHeader); marker != account.marker {
				t.Fatalf("step %d %s: X-Provimux-Account %q, want %s's", n, what, marker, account.name)
			}
		} else if got.status == http.StatusOK {
			t.Fatalf("step %d %s: the refusal came back as HTTP 200", n, what)
		}
		points := creditsBreakpoints(t, wire)
		if len(points) == 0 {
			t.Fatalf("step %d %s: no cache breakpoint: %s", n, what, wire)
		}
		hour := addsOf["cache.retention"] == "1h"
		for i, point := range points {
			if hour && point != "1h" || !hour && point != "" {
				t.Fatalf("step %d %s: %s's listings state %v; breakpoint %d of %d carries ttl %q: %s", n, what, account.name, addsOf, i, len(points), point, wire)
			}
		}
		if account.overridden {
			// No state moves.
		} else if s := answer["Anthropic-Ratelimit-Unified-Status"]; s == "allowed" || s == "allowed_warning" {
			account.hour = true
		} else if o := answer["Anthropic-Ratelimit-Unified-Overage-Status"]; s == "rejected" && (o == "allowed" || o == "allowed_warning") {
			account.hour = false
		}
		state := func(acc *fableAccount) string {
			var s string
			if acc.hour {
				s = "the hour (unknown or within the plan)"
			} else {
				s = "no added hour (on credits)"
			}
			if acc.overridden {
				s += ", its route overridden (takes no part: the hour)"
			}
			return s
		}
		fmt.Fprintf(captures, "- sent with the hour: %v. State after the answer: A %s; B %s\n", hour, state(a), state(b))
	}

	// (1) Within the plan: the hour. B too.
	step("A, first request: state unknown, answer within the plan", a, http.StatusOK, provimuxWithinPlanHeaders)
	step("B, within the plan", b, http.StatusOK, provimuxWithinPlanHeaders)
	step("A within the plan: ordinary turn with the hour; its answer confirms paid credits", a, http.StatusOK, provimuxOnCreditsHeaders)
	// (2) A's next ordinary turn: no added hour. B keeps the hour.
	step("A's next ordinary turn on credits: no added hour; answer credits (allowed_warning)", a, http.StatusOK, fableCreditsWarning)
	step("B while A is on credits: B keeps the hour", b, http.StatusOK, provimuxWithinPlanHeaders)
	// (3) Refusals keep A on credits.
	for _, refusal := range fableRefusals {
		step("A on credits, refusal: "+refusal.name, a, http.StatusTooManyRequests, refusal.headers)
	}
	step("A after the refusals: still on credits, no added hour; answer 200 without rate-limit headers", a, http.StatusOK, map[string]string{})
	step("B after A's refusals: B keeps the hour", b, http.StatusOK, provimuxWithinPlanHeaders)
	// (4) Included usage confirmed again: the next turn has the hour back.
	step("A on credits; its answer confirms included usage (allowed_warning)", a, http.StatusOK, fableWithinPlanWarning)
	step("A's next turn: the hour is back", a, http.StatusOK, provimuxWithinPlanHeaders)
	// (3) the other way: refusals keep A within the plan.
	for _, refusal := range fableRefusals {
		step("A within the plan, refusal: "+refusal.name, a, http.StatusTooManyRequests, refusal.headers)
	}
	step("A after the refusals: still within the plan, the hour", a, http.StatusOK, provimuxWithinPlanHeaders)
	// B's own state the other way: B on credits, A keeps the hour.
	step("B, its answer confirms paid credits", b, http.StatusOK, provimuxOnCreditsHeaders)
	step("A while B is on credits: A keeps the hour", a, http.StatusOK, provimuxWithinPlanHeaders)
	step("B on credits: no added hour; answer within the plan (allowed)", b, http.StatusOK, provimuxWithinPlanHeaders)
	step("B back within the plan: the hour", b, http.StatusOK, provimuxWithinPlanHeaders)

	// The review's credential override. A goes on credits first, so a route that followed any state would lose the hour.
	step("A, its answer confirms paid credits (before the override)", a, http.StatusOK, provimuxOnCreditsHeaders)
	override := func(on bool) {
		t.Helper()
		updated := a.auth.Clone()
		if on {
			updated.Attributes["header:Authorization"] = "Bearer " + b.token
		} else {
			delete(updated.Attributes, "header:Authorization")
		}
		var err error
		if a.auth, err = h.service.coreManager.Update(t.Context(), updated); err != nil {
			t.Fatal(err)
		}
		a.overridden, a.signs = on, map[bool]string{true: b.token, false: a.token}[on]
		fmt.Fprintf(captures, "\n_A's configuration %s `header:Authorization: Bearer <B's token>`._\n", map[bool]string{true: "now sets", false: "no longer sets"}[on])
	}
	override(true)
	step("A's route signs with B's token: as before the change, the hour; B's answer through it confirms credits", a, http.StatusOK, provimuxOnCreditsHeaders)
	step("A's route still signs with B's token: still the hour; answer within the plan", a, http.StatusOK, provimuxWithinPlanHeaders)
	step("B direct: B's own state untouched by the answers through A's route, the hour", b, http.StatusOK, map[string]string{})
	override(false)
	step("A direct again: A's own state untouched (credits), no added hour; answer within the plan", a, http.StatusOK, provimuxWithinPlanHeaders)
	step("A direct: the hour back", a, http.StatusOK, provimuxWithinPlanHeaders)
}

// fableCacheControls lists each cache_control of wire with its path, in Anthropic's evaluation order: top level, tools,
// system, messages.
func fableCacheControls(t *testing.T, wire string) []string {
	t.Helper()
	var doc struct {
		CacheControl any              `json:"cache_control"`
		Tools        []map[string]any `json:"tools"`
		System       any              `json:"system"`
		Messages     []struct {
			Content any `json:"content"`
		} `json:"messages"`
	}
	if err := moejson.Unmarshal([]byte(wire), &doc); err != nil {
		t.Fatal(err)
	}
	var out []string
	add := func(path string, cc any) {
		if cc == nil {
			return
		}
		raw, _ := moejson.Marshal(cc)
		out = append(out, fmt.Sprintf("`%s`: `%s`", path, raw))
	}
	add("cache_control", doc.CacheControl)
	for i, tool := range doc.Tools {
		add(fmt.Sprintf("tools.%d.cache_control", i), tool["cache_control"])
	}
	if blocks, ok := doc.System.([]any); ok {
		for i, block := range blocks {
			if item, ok := block.(map[string]any); ok {
				add(fmt.Sprintf("system.%d.cache_control", i), item["cache_control"])
			}
		}
	}
	for i, message := range doc.Messages {
		blocks, _ := message.Content.([]any)
		for j, block := range blocks {
			if item, ok := block.(map[string]any); ok {
				add(fmt.Sprintf("messages.%d.content.%d.cache_control", i, j), item["cache_control"])
			}
		}
	}
	if len(out) == 0 {
		out = append(out, "(none)")
	}
	return out
}

// fableHeaders writes headers in a stable order.
func fableHeaders(headers map[string]string) string {
	if len(headers) == 0 {
		return "(none)"
	}
	keys := make([]string, 0, len(headers))
	for k := range headers {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, "`"+k+": "+headers[k]+"`")
	}
	return strings.Join(parts, ", ")
}
