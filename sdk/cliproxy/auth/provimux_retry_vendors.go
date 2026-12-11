package auth

import (
	"net/http"
	"strings"

	"github.com/MoeForge/moego/ojson"
)

// provimuxOverloadAllowList is, per built-in executor (the account's provider), where and how its vendor's public
// documentation says "overloaded: the request was not processed; try again": the vendor's own API hosts (https, the
// default port), the statuses that carry it, and the structured value of the error body. It applies only there: an
// account of that executor with another base address, another status, or another body never gets a second try, and
// an executor without an entry never does.
var provimuxOverloadAllowList = map[string]provimuxVendorEntry{
	// Anthropic: "529 - overloaded_error: The API is temporarily overloaded" and "A 503 with overloaded_error counts
	// as a 5xx" (https://platform.claude.com/docs/en/api/errors); 502 is the status the owner's gateway received it
	// under. Its API is api.anthropic.com, the Claude executor's default base address.
	"claude": {
		hosts:    []string{"api.anthropic.com"},
		statuses: map[int]bool{529: true, http.StatusServiceUnavailable: true, http.StatusBadGateway: true},
		refusal: func(body []byte) bool {
			return ojson.GetBytesNoCopy(body, "type").String() == "error" &&
				ojson.GetBytesNoCopy(body, "error.type").String() == "overloaded_error"
		},
	},
	// OpenAI: "503 - Model temporarily overloaded. Type: service_unavailable_error, Code: server_is_overloaded. Cause:
	// The requested model is temporarily overloaded" (https://developers.openai.com/api/docs/guides/error-codes). Its
	// hosts: the API (api.openai.com) and the ChatGPT Codex backend the Codex executor uses by default (chatgpt.com).
	"codex": {
		hosts:    []string{"api.openai.com", "chatgpt.com"},
		statuses: map[int]bool{http.StatusServiceUnavailable: true},
		refusal: func(body []byte) bool {
			return ojson.GetBytesNoCopy(body, "error.code").String() == "server_is_overloaded" &&
				ojson.GetBytesNoCopy(body, "error.type").String() == "service_unavailable_error"
		},
	},
}

type provimuxVendorEntry struct {
	hosts    []string
	statuses map[int]bool
	refusal  func(body []byte) bool
}

// provimuxVendorHost reports whether a request went to one of the provider's own hosts: https, the default port. Tests,
// whose stand-ins listen on loopback, replace it (ProvimuxSetVendorHostsForTest).
var provimuxVendorHost = func(provider, scheme, host, port string) bool {
	entry, listed := provimuxOverloadAllowList[provider]
	if !listed || scheme != "https" || (port != "" && port != "443") {
		return false
	}
	for _, own := range entry.hosts {
		if strings.EqualFold(host, own) {
			return true
		}
	}
	return false
}

// ProvimuxSetVendorHostsForTest makes every host count as the provider's own, so that tests can put a loopback
// stand-in in the vendor's place, and returns the function that puts the real check back. For tests only.
func ProvimuxSetVendorHostsForTest() (restore func()) {
	previous := provimuxVendorHost
	provimuxVendorHost = func(string, string, string, string) bool { return true }
	return func() { provimuxVendorHost = previous }
}

// provimuxLimitCodes are the structured values that say a spend, quota, billing or rate limit. Checked before the
// allow-list, and they win wherever they appear in the body's code and type fields. Sources:
// OpenAI (https://developers.openai.com/api/docs/guides/error-codes): insufficient_quota, credit_balance_exhausted,
// organization_spend_limit_exceeded, project_spend_limit_exceeded, organization_usage_limit_exceeded, rate_limit_error,
// slow_down, rate_limit_exceeded; Anthropic (https://platform.claude.com/docs/en/api/errors): rate_limit_error,
// billing_error; Google (google.rpc.Code, https://github.com/googleapis/googleapis/blob/master/google/rpc/code.proto):
// RESOURCE_EXHAUSTED; the Codex backend as upstream's executor classifies it: usage_limit_reached,
// usage_not_included, turn_rate_limit_exceeded.
var provimuxLimitCodes = map[string]bool{
	"insufficient_quota": true, "credit_balance_exhausted": true, "organization_spend_limit_exceeded": true,
	"project_spend_limit_exceeded": true, "organization_usage_limit_exceeded": true, "rate_limit_error": true,
	"slow_down": true, "rate_limit_exceeded": true, "billing_error": true, "resource_exhausted": true,
	"usage_limit_reached": true, "usage_not_included": true, "turn_rate_limit_exceeded": true,
}

// ProvimuxOverloadRefusal is the table: whether a complete error response of status with the (decoded) body, received by
// an account of provider from the vendor's own host, is the vendor's documented overload refusal. A body with a limit
// code never is; otherwise the provider's allow-list entry decides (its statuses and its value), and a provider without
// one never is.
func ProvimuxOverloadRefusal(provider string, status int, body []byte) bool {
	entry, listed := provimuxOverloadAllowList[strings.ToLower(strings.TrimSpace(provider))]
	if !listed || !entry.statuses[status] {
		return false
	}
	if !ojson.ValidBytes(body) || provimuxCarriesLimitCode(body) {
		return false
	}
	return entry.refusal(body)
}

// provimuxCarriesLimitCode reports whether a code or type field of the body is a spend, quota, billing or rate-limit
// value: the top level and error object's type, code and status, and the reasons of error.details.
func provimuxCarriesLimitCode(body []byte) bool {
	for _, path := range []string{"type", "code", "status", "error.type", "error.code", "error.status"} {
		if provimuxLimitCodes[strings.ToLower(strings.TrimSpace(ojson.GetBytesNoCopy(body, path).String()))] {
			return true
		}
	}
	for _, detail := range ojson.GetBytesNoCopy(body, "error.details").Array() {
		if provimuxLimitCodes[strings.ToLower(strings.TrimSpace(detail.Get("reason").String()))] {
			return true
		}
	}
	return false
}
