package executor

import (
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"strings"
	"sync"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	cliproxyauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

// Native Claude Code selects the 1-hour cache only for a subscription login whose account is not drawing on usage
// credits (overage). Anthropic states that on its answers: the unified status "rejected" (the plan's own quota is spent)
// with the overage status "allowed" or "allowed_warning" (the request is served from credits). This keeps that state per
// account, from the latest answer that states it affirmatively, so the credential half of the gate
// (fp.ProfileClaudeCodeCLI) is joined by the account half.
//
// The account is the one the upstream bearer bills to, keyed by a one-way fingerprint of that bearer (SHA-256 of the
// token claudeCreds gives, never the token itself): a login and a configured key that send the same token share one
// state, and a new token under the same auth ID (a replaced login, a refreshed token) starts unknown.
//
// Only a route that signs with its own credential takes part. Where the account's configuration sets a header that
// carries or replaces the credential ("header:Authorization", "header:X-Api-Key", ...: claudeCredentialHeaders), the
// bearer on the wire is not the one claudeCreds gives: such a route records no answer and follows no state, and behaves
// exactly as before this change (the hour on ordinary turns).
//
// Until an answer for that bearer states it, the state is unknown and the account is treated as within its plan, as
// before. Only two answers change the state: on credits (above), and within the plan (the unified status "allowed" or
// "allowed_warning"). Every other answer leaves it as it was: no unified status (a gateway, an error before Anthropic),
// "rejected" with the overage status rejected, missing or unknown (Issue #5915's spend-cap refusal: nothing was served,
// from the plan or from credits), or a unified status this code does not know.

// claudeAccountsOnCredits holds, per bearer fingerprint, whether that account's latest affirmative answer said it draws
// on credits.
var claudeAccountsOnCredits sync.Map // string (claudeCreditsAccountKey) -> bool

// claudeCredentialHeaders are the headers that, configured on an account, carry or replace the credential the request
// is signed with.
var claudeCredentialHeaders = map[string]bool{
	"authorization": true, "x-api-key": true, "proxy-authorization": true, "api-key": true, "x-goog-api-key": true,
}

// claudeCreditsBearer is the bearer whose account auth's requests bill to, for the credits state: the credential
// claudeCreds gives, or "" (the route takes no part) where the account's configuration sets a credential header.
func claudeCreditsBearer(auth *cliproxyauth.Auth) string {
	if auth == nil {
		return ""
	}
	for key, value := range auth.Attributes {
		name, ok := strings.CutPrefix(key, "header:")
		if ok && claudeCredentialHeaders[strings.ToLower(strings.TrimSpace(name))] && strings.TrimSpace(value) != "" {
			return ""
		}
	}
	bearer, _ := claudeCreds(auth)
	return bearer
}

// claudeCreditsAccountKey is the key of the account bearer bills to: a one-way fingerprint of the bearer, "" for none.
func claudeCreditsAccountKey(bearer string) string {
	bearer = strings.TrimSpace(bearer)
	if bearer == "" {
		return ""
	}
	sum := sha256.Sum256([]byte(bearer))
	return hex.EncodeToString(sum[:])
}

// claudeCreditsStateFromHeaders reads Anthropic's answer headers: onCredits, and whether they state it affirmatively
// (known). Only "rejected" with overage "allowed"/"allowed_warning" (credits) and "allowed"/"allowed_warning" (within
// the plan) are known; anything else is not.
func claudeCreditsStateFromHeaders(headers http.Header) (onCredits, known bool) {
	if headers == nil {
		return false, false
	}
	status := strings.ToLower(strings.TrimSpace(headers.Get("Anthropic-Ratelimit-Unified-Status")))
	switch status {
	case "allowed", "allowed_warning":
		return false, true
	case "rejected":
		switch strings.ToLower(strings.TrimSpace(headers.Get("Anthropic-Ratelimit-Unified-Overage-Status"))) {
		case "allowed", "allowed_warning":
			return true, true
		}
	}
	return false, false
}

// recordClaudeAccountCredits takes the credits state from one answer to a request on auth's route, for the account its
// bearer (claudeCreditsBearer) bills to, and logs one line (naming auth, never the bearer) when that account enters or
// leaves credits. A route with a configured credential header records nothing.
func recordClaudeAccountCredits(auth *cliproxyauth.Auth, headers http.Header) {
	key := claudeCreditsAccountKey(claudeCreditsBearer(auth))
	if key == "" {
		return
	}
	onCredits, known := claudeCreditsStateFromHeaders(headers)
	if !known {
		return
	}
	previous, had := claudeAccountsOnCredits.Swap(key, onCredits)
	wasOnCredits := had && previous.(bool)
	if onCredits == wasOnCredits {
		return
	}
	authID := ""
	if auth != nil {
		authID = auth.ID
	}
	if onCredits {
		log.Infof("claude executor: account of auth %s draws on usage credits; normal turns no longer get the 1-hour cache", authID)
	} else {
		log.Infof("claude executor: account of auth %s is back within its plan; normal turns get the 1-hour cache again", authID)
	}
}

// claudeAccountOnCredits reports whether the account auth's bearer (claudeCreditsBearer) bills to drew on credits in its
// latest affirmative answer; false for a route with a configured credential header.
func claudeAccountOnCredits(auth *cliproxyauth.Auth) bool {
	key := claudeCreditsAccountKey(claudeCreditsBearer(auth))
	if key == "" {
		return false
	}
	v, ok := claudeAccountsOnCredits.Load(key)
	return ok && v.(bool)
}

// claudeAccountCloaked is the executor's cloaking decision on auth for a client that is not Claude Code itself:
// resolveClaudeWirePolicy's Cloak, which applyCloakingInternalDoc returns as "cloaked" to both executor paths. Provimux's
// contract 2 reads it for "adds" (sdk/cliproxy, by name).
func claudeAccountCloaked(cfg *config.Config, auth *cliproxyauth.Auth, apiKey string) bool {
	policy, _ := resolveClaudeWirePolicy(cfg, auth, apiKey, false)
	return policy.Cloak
}

// claudeAdds1hCacheTTL is the decision to give each cache breakpoint the executor owns on a normal turn the 1-hour
// ttl: the hour is part of Claude Code's disguise, so the request must be cloaked (with cloaking off for the account,
// "never" or "uncloak", no hour at all, whether or not the client placed markers), with the Claude Code fingerprint,
// on an account not drawing on credits. Both executor paths call it with their "cloaked"; Provimux's contract 2 calls
// it with claudeAccountCloaked (sdk/cliproxy, by name). On credits the executor adds no hour at all; cache placement
// and cloaking's markers are otherwise unchanged.
func claudeAdds1hCacheTTL(fp claudeFingerprintPolicy, cloaked bool, auth *cliproxyauth.Auth) bool {
	return cloaked && fp.ProfileClaudeCodeCLI && !claudeAccountOnCredits(auth)
}
