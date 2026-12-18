package provimux

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// An OpenAI API key and a ChatGPT login serve one model on one gateway, as for
// a Pi user with both. Each conversation's record names the account that
// answered it and lives as long as that answer's wire states: a key sends the
// 12h prompt cache Pi asks for, a login's wire carries none.

const (
	keyConversation   = "key-conversation"
	loginConversation = "login-conversation"
)

// pinnedAccount is one of the fixture's two accounts: other is cooled down so
// that it answers, entry prefixes its receipts and cache ends its quotes.
type pinnedAccount struct {
	id, other, token, entry, cache string
}

var (
	pinnedKey   = pinnedAccount{id: "keeper-rk", other: "keeper-la", token: "token-rk", entry: "openai/", cache: `; cache="12h"`}
	pinnedLogin = pinnedAccount{id: "keeper-la", other: "keeper-rk", token: "token-la", entry: "openai-codex/"}
)

// newKeyAndLoginFixture registers login la and OpenAI API key rk at equal
// priority.
func newKeyAndLoginFixture(t *testing.T) *responsesKeeperFixture {
	return newCodexLoginFixture(t, nil, func(a *coreauth.Auth) {
		if a.ID == pinnedKey.id {
			a.Attributes = map[string]string{"priority": "-13", "auth_kind": "apikey", "api_key": pinnedKey.token, "base_url": "https://api.openai.com/v1"}
			a.Metadata = nil
		}
	}, "la", "rk")
}

func conversationHeaders(session string) http.Header {
	return http.Header{"X-Client-Request-Id": {session}, handlers.ProvimuxProtocolHeader: {"3"}}
}

// twelveHourBody is a Pi turn of session that states a 12h prompt cache.
func twelveHourBody(session string) string {
	return strings.Replace(codexLoginBody(`,"prompt_cache_options":{"ttl":"12h"}`), responsesKeeperSession, session, 1)
}

// answer has account answer one ordinary turn of session and returns its quote.
func (f *responsesKeeperFixture) answer(account pinnedAccount, session string) string {
	f.t.Helper()
	f.cool(account.other)
	defer f.heal(account.other)
	out := f.post("/v1/responses", twelveHourBody(session), conversationHeaders(session))
	receipt := responsesReceipt(out)
	calls := f.peer.calls()
	if !strings.HasPrefix(receipt.Get("entry").String(), account.entry) || calls[len(calls)-1].token != account.token {
		f.t.Fatalf("ordinary answer of %s: receipt=%s arrivals=%v", session, receipt.Raw, calls)
	}
	requireUnstatedBilling(f.t, out)
	return codexLoginQuote(receipt) + account.cache
}

// pin checks one guarded send of session on account, sent as its ordinary
// sends go, with billing unstated.
func (f *responsesKeeperFixture) pin(account pinnedAccount, session, quote string) {
	f.t.Helper()
	before := len(f.peer.calls())
	out := f.guarded(conversationHeaders(session), quote, twelveHourBody(session))
	if account == pinnedLogin {
		f.acceptLogin(out, before, "la", quote)
		return
	}
	f.accept(out, before, account.token, strings.SplitN(quote, ";", 2)[0])
	requireUnstatedBilling(f.t, out)
	if sent := f.wire.last(); sent.URL.String() != "https://api.openai.com/v1/responses" ||
		sent.Header.Get("Authorization") != "Bearer "+account.token || len(sent.Header.Values("Chatgpt-Account-Id")) != 0 {
		f.t.Fatalf("guarded key wire %s %v", sent.URL, sent.Header)
	}
}

func (f *responsesKeeperFixture) refuseIn(session, quote string) {
	f.t.Helper()
	f.refuse(conversationHeaders(session), quote, twelveHourBody(session))
}

// Both accounts can be pinned, and each pin holds only in its own
// conversation, on its own account, entry and cache: every crossed quote
// refuses with zero sends and leaves both records in place. A login that moves
// to another workspace refuses its pin, and the key's still sends.
func TestKeeperPinKeyAndLoginIsolated(t *testing.T) {
	f := newKeyAndLoginFixture(t)
	out := httptest.NewRecorder()
	f.handler.ServeHTTP(out, f.request(http.MethodGet, "/v1/models", keeperClient, "", http.Header{handlers.ProvimuxProtocolHeader: {"3"}}))
	if rows := keeperPinRows(t, out.Body.Bytes()); out.Code != 200 || len(rows) != 1 || rows[`codex["responses"]`] != 2 {
		t.Fatalf("protocol-3 list %d account pins %v", out.Code, rows)
	}

	keyQuote := f.answer(pinnedKey, keyConversation)
	loginQuote := f.answer(pinnedLogin, loginConversation)
	keyMarker, loginMarker := strings.SplitN(keyQuote, ";", 2)[0], strings.SplitN(loginQuote, ";", 2)[0]
	f.pin(pinnedKey, keyConversation, keyQuote)
	f.pin(pinnedLogin, loginConversation, loginQuote)

	for _, crossed := range []struct{ session, quote string }{
		{loginConversation, keyQuote},
		{keyConversation, loginQuote},
		{keyConversation, loginMarker + strings.TrimPrefix(keyQuote, keyMarker)},
		{loginConversation, keyMarker + strings.TrimPrefix(loginQuote, loginMarker)},
		{keyConversation, strings.Replace(keyQuote, `entry="openai/`, `entry="openai-codex/`, 1)},
		{loginConversation, strings.Replace(loginQuote, `entry="openai-codex/`, `entry="openai/`, 1)},
		{keyConversation, strings.TrimSuffix(keyQuote, pinnedKey.cache)},
		{loginConversation, loginQuote + pinnedKey.cache},
	} {
		f.refuseIn(crossed.session, crossed.quote)
	}
	f.pin(pinnedKey, keyConversation, keyQuote)
	f.pin(pinnedLogin, loginConversation, loginQuote)

	login, _ := f.manager.GetByID(pinnedLogin.id)
	login.Metadata["account_id"] = "workspace-other"
	f.update(login)
	f.refuseIn(loginConversation, loginQuote)
	f.pin(pinnedKey, keyConversation, keyQuote)
}

// The key's record lives the 12h its wire stated, the login's the 1h affinity
// TTL, though Pi asked the login for 12h too: both cover a keeper's 30m refresh.
// Each pin restarts its record's idle time, so each step ages from the last pin.
func TestKeeperPinKeyAndLoginLifetimes(t *testing.T) {
	f := newKeyAndLoginFixture(t)
	keyQuote := f.answer(pinnedKey, keyConversation)
	loginQuote := f.answer(pinnedLogin, loginConversation)
	age := func(seconds int) { coreauth.ProvimuxKeeperAgeForTest(f.manager, time.Duration(seconds)*time.Second) }

	age(1800)
	f.pin(pinnedKey, keyConversation, keyQuote)
	f.pin(pinnedLogin, loginConversation, loginQuote)
	age(3600)
	f.refuseIn(loginConversation, loginQuote)
	f.pin(pinnedKey, keyConversation, keyQuote)
	for _, seconds := range []int{41040, 43180} {
		age(seconds)
		f.pin(pinnedKey, keyConversation, keyQuote)
	}
	age(43200)
	f.refuseIn(keyConversation, keyQuote)
}

// One conversation answered by the key and then by the login keeps only the
// login's record, with the login's terms and lifetime: the key's quote
// refuses, and the login's expires after the affinity TTL, not 12h.
func TestKeeperPinKeyThenLoginOneConversation(t *testing.T) {
	f := newKeyAndLoginFixture(t)
	keyQuote := f.answer(pinnedKey, keyConversation)
	loginQuote := f.answer(pinnedLogin, keyConversation)
	f.refuseIn(keyConversation, keyQuote)
	f.pin(pinnedLogin, keyConversation, loginQuote)
	coreauth.ProvimuxKeeperAgeForTest(f.manager, time.Hour)
	f.refuseIn(keyConversation, loginQuote)
}
