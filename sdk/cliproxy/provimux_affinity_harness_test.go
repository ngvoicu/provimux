package cliproxy

import (
	"context"
	"crypto/sha256"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	cliproxysession "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

func pmxBool(v bool) *bool { return &v }

// pmxOn is routing.session-affinity-persist: true.
var pmxOn = pmxBool(true)

func pmxClaude(id, account string) *coreauth.Auth {
	return &coreauth.Auth{ID: id, Provider: "claude", Status: coreauth.StatusActive,
		Attributes: map[string]string{"auth_kind": "oauth"},
		Metadata:   map[string]any{"account_uuid": account, "organization_uuid": "org-" + account, "email": "shared@example.invalid"}}
}

// pmxService is a service with session affinity, its selector built the way Run builds it, its
// KV store at kvPath ("" = <dir>/kv.db). It ends with the test (pmxEnd).
func pmxService(t *testing.T, dir, kvPath string, persist *bool, auths ...*coreauth.Auth) *Service {
	t.Helper()
	cfg := &config.Config{}
	cfg.AuthDir = dir
	cfg.KVStore.Path = kvPath
	cfg.Routing.SessionAffinity = true
	cfg.Routing.SessionAffinityPersist = persist
	cfg.APIKeys = []string{pmxClientKey}
	manager := coreauth.NewManager(nil, newRoutingSelector(normalizedRoutingRuntimeState(cfg)), nil)
	for _, auth := range auths {
		if _, err := manager.Register(context.Background(), auth); err != nil {
			t.Fatal(err)
		}
	}
	s := &Service{cfg: cfg, coreManager: manager}
	t.Cleanup(func() { pmxEnd(s) })
	return s
}

// pmxEnd is the end of the service's process without a stop: its loop ends, nothing is written,
// and its lock on the store goes (as the kernel releases it when a process ends).
func pmxEnd(s *Service) {
	value, ok := provimuxAffinityRuntimes.Load(s)
	if !ok {
		return
	}
	rt := value.(*provimuxAffinityRuntime)
	rt.statusMu.Lock()
	stop, done := rt.stop, rt.done
	rt.stop, rt.done = nil, nil
	rt.statusMu.Unlock()
	if stop != nil {
		close(stop)
		<-done
	}
	rt.cancelled.Store(true)
	if rt.writeMu.TryLock() {
		rt.releaseLock()
		rt.writeMu.Unlock()
	}
	provimuxAffinityRuntimes.Delete(s)
}

func pmxSessionOpts(session string) cliproxyexecutor.Options {
	return pmxSessionOptsOf(pmxClientKey, session)
}

// pmxClientKey is the client key the test gateway is configured with. Since 8.1.10 upstream keeps a
// binding per caller scope (the client key's), and a restore puts a binding back only for a client
// key configured then.
const pmxClientKey = "provimux-test-client-key"

func pmxSessionOptsOf(clientKey, session string) cliproxyexecutor.Options {
	return cliproxyexecutor.Options{Headers: http.Header{"X-Session-Id": []string{session}}, Metadata: map[string]any{cliproxyexecutor.CallerScopeMetadataKey: cliproxysession.CallerScope(clientKey)}}
}

func pmxBind(t *testing.T, s *Service, session string, auths ...*coreauth.Auth) string {
	t.Helper()
	picked, err := s.coreManager.Selector().Pick(context.Background(), "mixed", "provimux-test-model", pmxSessionOpts(session), auths)
	if err != nil {
		t.Fatal(err)
	}
	return picked.ID
}

func pmxBound(s *Service, session string) (string, string) {
	affinity, _ := s.coreManager.Selector().(*coreauth.SessionAffinitySelector)
	// The requests carry pmxClientKey's caller scope, and since 8.1.10 upstream keeps the binding under it.
	return affinity.ProvimuxLookupAffinityInScope("mixed", "provimux-test-model", session, cliproxysession.CallerScope(pmxClientKey))
}

// pmxWrite writes a snapshot now, as a periodic write does.
func pmxWrite(s *Service) ProvimuxAffinityPersistStatus {
	rt := s.provimuxAffinityRuntime()
	s.provimuxAffinityTick(rt, true)
	return rt.currentStatus()
}

// pmxStart starts as Run does (restore once, then the loop) and returns the state.
func pmxStart(t *testing.T, s *Service) ProvimuxAffinityPersistStatus {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	s.provimuxAffinityStart(ctx)
	return s.provimuxAffinityRuntime().currentStatus()
}

func pmxPaths(t *testing.T, s *Service) (string, string) {
	t.Helper()
	snapshot, key, err := provimuxAffinityPaths(s.cfg)
	if err != nil {
		t.Fatal(err)
	}
	return snapshot, key
}

func pmxExists(path string) bool {
	_, err := os.Lstat(path)
	return err == nil
}

func pmxSum(t *testing.T, path string) [32]byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return sha256.Sum256(data)
}

// pmxSecret reads the installation key's secret straight from its file.
func pmxSecret(t *testing.T, key string) []byte {
	t.Helper()
	data, err := os.ReadFile(key)
	if err != nil {
		t.Fatal(err)
	}
	return data[len(provimuxAffinityKeyMagic) : len(provimuxAffinityKeyMagic)+provimuxAffinityKeySize]
}

// pmxSessions decrypts the snapshot and lists its sessions' ids.
func pmxSessions(t *testing.T, snapshot, key string) []string {
	t.Helper()
	data, err := os.ReadFile(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	state, err := provimuxAffinityOpen(pmxSecret(t, key), data)
	if err != nil {
		t.Fatal(err)
	}
	var out []string
	for _, session := range state.Sessions {
		out = append(out, session.SessionID)
	}
	return out
}

// pmxAffinityLines counts the lines of this feature at level (exactly).
func pmxAffinityLines(hook *logtest.Hook, level log.Level) int {
	n := 0
	for _, entry := range hook.AllEntries() {
		if entry.Level == level && strings.HasPrefix(entry.Message, "session affinity:") {
			n++
		}
	}
	return n
}

// pmxBindOn binds session to target, of two auths: a probe session is bound first until one lands on the other auth,
// so that the next new binding goes to target (the fallback takes turns).
func pmxBindOn(t *testing.T, s *Service, session string, target *coreauth.Auth, auths ...*coreauth.Auth) {
	t.Helper()
	for i := 0; i < 4; i++ {
		probe := session + "-probe-" + string(rune('a'+i))
		if got := pmxBind(t, s, probe, auths...); got == target.ID {
			continue
		}
		if got := pmxBind(t, s, session, auths...); got != target.ID {
			t.Fatalf("premise: %s went to %s after a probe on the other auth", session, got)
		}
		return
	}
	t.Fatalf("could not bind %s to %s", session, target.ID)
}

// pmxNoIDs is a Claude login whose file holds no account ids yet.
func pmxNoIDs(id string) *coreauth.Auth {
	return &coreauth.Auth{ID: id, Provider: "claude", Status: coreauth.StatusActive,
		Attributes: map[string]string{"auth_kind": "oauth"}, Metadata: map[string]any{"email": "shared@example.invalid"}}
}
