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

func keeperTestTurn(m *Manager, caller, model, sessionID string) *KeeperTurn {
	m.mu.RLock()
	authority := m.keeperAuthorityLocked()
	m.mu.RUnlock()
	turn := &KeeperTurn{manager: m, authority: authority, key: keeperKey{Caller: caller, Model: model,
		Identity: session.KeeperIdentity{Family: "pi", Role: "root", Session: sessionID}}}
	wire := &keeperpin.Wire{Model: model, Terms: keeperpin.Terms{Retention: "5m"}}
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
	if !keeperProtocols[keeperpin.Responses].vouch(key) || gen.marker == "" {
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
