package openai

import (
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/origin"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Provimux: protocol-3 `forecast.answered`: deduplicated non-null refs newest
// first, scoped strictly to (caller key, credential, marker, requested model).
func TestProvimuxAnsweredRefs(t *testing.T) {
	t.Cleanup(origin.ShippedGatewayForTests(true))
	was := logging.SetProvimuxAnsweredBy(true)
	t.Cleanup(func() { logging.SetProvimuxAnsweredBy(was); coreauth.SetProvimuxAnswered(nil, nil) })
	// date-safe: fixed timestamp for a pure unit test; no wall-clock comparison.
	at := time.Date(2030, 1, 2, 23, 59, 59, 0, time.FixedZone("provimux-test", 3600))
	coreauth.SetProvimuxAnswered(func(string, string) string { return "" }, func(client string, all bool, authID, marker, model string) []coreauth.ProvimuxAnsweredItem {
		if marker == "a.aaaaaaaaaaaaaaaaaaaa" && model == "m" && authID == "cred" && (all || client == "k.client") {
			return []coreauth.ProvimuxAnsweredItem{
				{Entry: "p/newest", At: at},
				{Entry: "", At: at.Add(-time.Minute)},
				{Entry: "p/newest", At: at.Add(-2 * time.Minute)},
				{Entry: "p/older", At: at.Add(-time.Hour)},
			}
		}
		return nil
	})
	if got := provimuxAnsweredRefs("k.client", "cred", "", "m"); got == nil || len(got) != 0 {
		t.Fatalf("without a marker: %#v, want empty non-nil slice", got)
	}
	if got := provimuxAnsweredRefs("k.other", "cred", "a.aaaaaaaaaaaaaaaaaaaa", "m"); got == nil || len(got) != 0 {
		t.Fatalf("another caller key: %#v, want empty non-nil slice", got)
	}
	got := provimuxAnsweredRefs("k.client", "cred", "a.aaaaaaaaaaaaaaaaaaaa", "m")
	if len(got) != 2 || got[0] != "p/newest" || got[1] != "p/older" {
		t.Fatalf("refs = %#v, want [p/newest p/older]", got)
	}
}
