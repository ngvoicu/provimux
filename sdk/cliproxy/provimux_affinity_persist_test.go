package cliproxy

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	cliproxysession "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	sdktranslator "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

// The default: on whenever session affinity is on, by the owner's rule, in one constant; both values
// of the constant are covered. Not set, with session affinity on: the bindings are written and come
// back. Not set, with session affinity off, in Home mode or with the KV store disabled: nothing.
func TestProvimuxAffinityDefault(t *testing.T) {
	if !provimuxAffinityPersistDefault {
		t.Fatal("routing.session-affinity-persist is off by default; the owner's rule is on whenever session affinity is on")
	}
	cfg := &config.Config{}
	if setting, set, on, reason := provimuxAffinityMode(cfg); !setting || set || on || reason != provimuxReasonAffinityOff {
		t.Fatalf("not set, session affinity off: %v %v %v %s", setting, set, on, reason)
	}
	cfg.Routing.SessionAffinity = true
	if setting, set, on, reason := provimuxAffinityModeWith(cfg, false); setting || set || on || reason != provimuxReasonSwitchOff {
		t.Fatalf("default off: %v %v %v %s", setting, set, on, reason)
	}
	if setting, set, on, reason := provimuxAffinityModeWith(cfg, true); !setting || set || !on || reason != "" {
		t.Fatalf("default on: %v %v %v %s", setting, set, on, reason)
	}
	for _, byDefault := range []bool{false, true} {
		cfg.Routing.SessionAffinityPersist = pmxBool(!byDefault)
		if setting, set, on, _ := provimuxAffinityModeWith(cfg, byDefault); setting == byDefault || !set || on == byDefault {
			t.Fatalf("default %v, set to %v: %v %v %v", byDefault, !byDefault, setting, set, on)
		}
	}
	// Not set, session affinity on: the first start of this build finds no file, the stop writes
	// both, and the next start puts the conversation back on its account.
	dir := t.TempDir()
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	first := pmxService(t, dir, "", nil, a, b)
	snapshot, key := pmxPaths(t, first)
	if pmxExists(snapshot) || pmxExists(key) {
		t.Fatal("premise: files before the first start")
	}
	status := pmxStart(t, first)
	if !status.Setting || status.Set || !status.InEffect || status.Reason != "" || status.RestoredAtStart != nil || status.StartNote != "no snapshot" {
		t.Fatalf("first start, not set: %+v", status)
	}
	pmxBind(t, first, "provimux-test-primer", a, b)
	bound := pmxBind(t, first, "provimux-test-session", a, b)
	first.provimuxAffinityStop()
	if !pmxExists(snapshot) || !pmxExists(key) {
		t.Fatal("not set: the stop wrote no files")
	}
	if sessions := pmxSessions(t, snapshot, key); len(sessions) != 2 {
		t.Fatalf("sessions written: %v", sessions)
	}
	second := pmxService(t, dir, "", nil, a, b)
	status = pmxStart(t, second)
	if !status.InEffect || status.RestoredAtStart == nil || status.RestoredAtStart.Sessions != 2 {
		t.Fatalf("second start, not set: %+v", status)
	}
	if id, state := pmxBound(second, "provimux-test-session"); state != "bound" || id != bound {
		t.Fatalf("bound to %s, after the restart %s (%s)", bound, id, state)
	}
	second.provimuxAffinityStop()

	// Not set, with session affinity off, in Home mode or with the KV store disabled: no file, and
	// the state names the cause.
	for _, tc := range []struct {
		name   string
		change func(*config.Config)
		reason string
	}{
		{"session affinity off", func(c *config.Config) { c.Routing.SessionAffinity = false }, provimuxReasonAffinityOff},
		{"home mode", func(c *config.Config) { c.Home.Enabled = true }, provimuxReasonHome},
		{"kv store disabled", func(c *config.Config) { c.KVStore.Disabled = true }, provimuxReasonKVStoreOff},
	} {
		dir := t.TempDir()
		s := pmxService(t, dir, "", nil, a, b)
		tc.change(s.cfg)
		pmxBind(t, s, "provimux-test-session", a, b)
		status := pmxStart(t, s)
		pmxWrite(s)
		s.provimuxAffinityStop()
		if !status.Setting || status.Set || status.InEffect || status.Reason != tc.reason || status.RestoredAtStart != nil {
			t.Fatalf("%s, not set: state %+v", tc.name, status)
		}
		if entries, _ := os.ReadDir(dir); len(entries) != 0 {
			t.Fatalf("%s, not set: files %v", tc.name, entries)
		}
	}
}

// Finding 9: what the file holds, decrypted, against the README's list: the session ids clients
// sent, as they sent them (an e-mail address a client sends as its session id included), model
// names, the derived identities of conversations without an id, account tokens; no client key,
// caller-scope hash, login file name, login e-mail, account id, or conversation content. Without
// the key the file shows none of them.
func TestProvimuxAffinityWhatTheFileHolds(t *testing.T) {
	dir := t.TempDir()
	a, b := pmxClaude("provimux-test-a@example.invalid.json", "acc-a-uuid"), pmxClaude("provimux-test-b@example.invalid.json", "acc-b-uuid")
	s := pmxService(t, dir, "", pmxOn, a, b)
	pmxStart(t, s)
	const clientKey = "provimux-test-client-key-secret"
	scope := cliproxysession.CallerScope(clientKey)
	selector := s.coreManager.Selector()
	explicit := cliproxyexecutor.Options{Headers: http.Header{"X-Session-Id": []string{"provimux-test-session-id"}}, Metadata: map[string]any{cliproxyexecutor.CallerScopeMetadataKey: scope}}
	if _, err := selector.Pick(context.Background(), "mixed", "provimux-test-model", explicit, []*coreauth.Auth{a, b}); err != nil {
		t.Fatal(err)
	}
	// A client that sends an e-mail address as metadata.user_id: upstream uses it as the session id.
	userID := []byte(`{"metadata":{"user_id":"reader@example.invalid"},"messages":[{"role":"user","content":"provimux-test private prompt"}]}`)
	byUser := cliproxyexecutor.Options{OriginalRequest: userID, SourceFormat: sdktranslator.FormatOpenAI, Metadata: map[string]any{cliproxyexecutor.CallerScopeMetadataKey: scope}}
	_, byUser = cliproxysession.Enrich(cliproxyexecutor.Request{Payload: userID, Format: sdktranslator.FormatOpenAI}, byUser)
	if _, err := selector.Pick(context.Background(), "mixed", "provimux-test-model", byUser, []*coreauth.Auth{a, b}); err != nil {
		t.Fatal(err)
	}
	body := []byte(`{"model":"provimux-test-model","instructions":"provimux-test system prompt","input":[{"type":"message","role":"user","content":"provimux-test question text"}]}`)
	noID := cliproxyexecutor.Options{SourceFormat: sdktranslator.FormatOpenAIResponse, OriginalRequest: body, Metadata: map[string]any{}}
	_, noID = cliproxysession.Enrich(cliproxyexecutor.Request{Payload: body, Format: sdktranslator.FormatOpenAIResponse}, noID)
	if _, err := selector.Pick(context.Background(), "mixed", "provimux-test-model", noID, []*coreauth.Auth{a, b}); err != nil {
		t.Fatal(err)
	}
	pmxWrite(s)
	snapshot, key := pmxPaths(t, s)
	data, _ := os.ReadFile(snapshot)
	plain, err := provimuxAffinityUnseal(pmxSecret(t, key), data)
	if err != nil {
		t.Fatal(err)
	}
	derived := cliproxysession.DerivedID(noID.Metadata)
	for _, held := range []string{"provimux-test-session-id", "reader@example.invalid", "provimux-test-model", derived} {
		if !bytes.Contains(plain, []byte(held)) {
			t.Errorf("the plaintext does not hold %q", held)
		}
		if bytes.Contains(data, []byte(held)) {
			t.Errorf("the file holds %q without the key", held)
		}
	}
	for _, absent := range []string{clientKey, scope, a.ID, b.ID, "provimux-test-a@example", "shared@example.invalid", "acc-a-uuid", "org-acc-a-uuid", "provimux-test question text", "provimux-test system prompt", "provimux-test private prompt"} {
		if bytes.Contains(plain, []byte(absent)) {
			t.Errorf("the plaintext holds %q", absent)
		}
	}
}

// Finding 11: whenever the feature is not in effect, for any reason and any combination of them
// (the setting false, session affinity off, Home mode, KV store disabled; each also with the setting
// not set, which alone means on), our files from an earlier run are removed, nothing is restored and
// nothing is written.
func TestProvimuxAffinityOffMeansGone(t *testing.T) {
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	causes := []string{"switch off", "not set", "session affinity off", "home mode", "kv store disabled"}
	for mask := 1; mask < 1<<len(causes); mask++ {
		if mask&3 == 3 {
			continue // off and not set at once
		}
		if mask == 2 {
			continue // not set alone: on (TestProvimuxAffinityDefault)
		}
		var names []string
		for i, cause := range causes {
			if mask&(1<<i) != 0 {
				names = append(names, cause)
			}
		}
		for _, earlier := range []bool{true, false} {
			t.Run(fmt.Sprintf("%s, files of an earlier run %v", strings.Join(names, " + "), earlier), func(t *testing.T) {
				dir := t.TempDir()
				if earlier {
					on := pmxService(t, dir, "", pmxOn, a, b)
					pmxStart(t, on)
					pmxBind(t, on, "provimux-test-session", a, b)
					pmxWrite(on)
					pmxEnd(on)
				}
				s := pmxService(t, dir, "", pmxOn, a, b)
				if mask&1 != 0 {
					s.cfg.Routing.SessionAffinityPersist = pmxBool(false)
				}
				if mask&2 != 0 {
					s.cfg.Routing.SessionAffinityPersist = nil
				}
				if mask&4 != 0 {
					s.cfg.Routing.SessionAffinity = false
				}
				if mask&8 != 0 {
					s.cfg.Home.Enabled = true
				}
				if mask&16 != 0 {
					s.cfg.KVStore.Disabled = true
				}
				pmxBind(t, s, "provimux-test-other", a, b)
				status := pmxStart(t, s)
				snapshot, key := pmxPaths(t, s)
				if pmxExists(snapshot) || pmxExists(key) {
					t.Fatal("files remain after the start")
				}
				if status.InEffect || status.RestoredAtStart != nil {
					t.Fatalf("state %+v", status)
				}
				if id, state := pmxBound(s, "provimux-test-session"); state == "bound" {
					t.Fatalf("restored to %s", id)
				}
				pmxWrite(s)
				s.provimuxAffinityStop()
				entries, _ := os.ReadDir(dir)
				if len(entries) != 0 {
					t.Fatalf("files written: %v", entries)
				}
			})
		}
	}
}

// The switch: the reasons a client is told; a reload that turns it off removes the files within
// one check, on again writes.
func TestProvimuxAffinitySwitch(t *testing.T) {
	cfg := &config.Config{}
	if _, _, on, reason := provimuxAffinityMode(cfg); on || reason != provimuxReasonAffinityOff {
		t.Fatalf("affinity off: %v %s", on, reason)
	}
	cfg.Routing.SessionAffinity = true
	cfg.Routing.SessionAffinityPersist = pmxOn
	if setting, set, on, reason := provimuxAffinityMode(cfg); !setting || !set || !on || reason != "" {
		t.Fatalf("on: %v %v %v %s", setting, set, on, reason)
	}
	cfg.Routing.SessionAffinityPersist = pmxBool(false)
	if _, set, on, reason := provimuxAffinityMode(cfg); !set || on || reason != provimuxReasonSwitchOff {
		t.Fatalf("off: %v %v %s", set, on, reason)
	}
	cfg.Routing.SessionAffinityPersist = nil
	if setting, set, on, reason := provimuxAffinityMode(cfg); !setting || set || !on || reason != "" {
		t.Fatalf("not set: %v %v %v %s", setting, set, on, reason)
	}
	cfg.Routing.SessionAffinityPersist = pmxOn
	cfg.KVStore.Disabled = true
	if _, _, on, reason := provimuxAffinityMode(cfg); on || reason != provimuxReasonKVStoreOff {
		t.Fatalf("kv off: %v %s", on, reason)
	}
	cfg.Home.Enabled = true
	if _, _, on, reason := provimuxAffinityMode(cfg); on || reason != provimuxReasonHome {
		t.Fatalf("home: %v %s", on, reason)
	}

	SetProvimuxAffinitySnapshotInterval(50 * time.Millisecond)
	defer SetProvimuxAffinitySnapshotInterval(0)
	dir := t.TempDir()
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	s := pmxService(t, dir, "", pmxOn, a, b)
	pmxBind(t, s, "provimux-test-session", a, b)
	pmxStart(t, s)
	defer s.provimuxAffinityStop()
	snapshot, key := pmxPaths(t, s)
	waitFor := func(what string, cond func() bool) {
		t.Helper()
		deadline := time.Now().Add(30 * time.Second)
		for !cond() {
			if time.Now().After(deadline) {
				t.Fatalf("timed out waiting for %s", what)
			}
			time.Sleep(10 * time.Millisecond)
		}
	}
	waitFor("a periodic snapshot", func() bool { return pmxExists(snapshot) })
	reload := func(persist *bool) {
		next := *s.cfg
		next.Routing.SessionAffinityPersist = persist
		s.cfgMu.Lock()
		s.cfg = &next
		s.cfgMu.Unlock()
	}
	// Off, then back on: by setting it true, and by removing the line (not set means on).
	for _, on := range []*bool{pmxOn, nil} {
		reload(pmxBool(false))
		waitFor("the files removed", func() bool { return !pmxExists(snapshot) && !pmxExists(key) })
		pmxWrite(s)
		if pmxExists(snapshot) || pmxExists(key) {
			t.Fatal("a file was written with the switch off")
		}
		if status := s.provimuxAffinityRuntime().currentStatus(); status.InEffect || status.Reason != provimuxReasonSwitchOff || status.Setting || !status.Set {
			t.Fatalf("status %+v", status)
		}
		reload(on)
		waitFor("a snapshot after the switch is back on", func() bool { return pmxExists(snapshot) })
		if status := s.provimuxAffinityRuntime().currentStatus(); !status.InEffect || status.Reason != "" || !status.Setting || status.Set != (on != nil) {
			t.Fatalf("back on (set %v): status %+v", on != nil, status)
		}
	}
}

// What one snapshot costs with 10,000 sessions, and how long the session cache's read lock is held
// for the copy.
func TestProvimuxAffinitySnapshotCost(t *testing.T) {
	if testing.Short() {
		t.Skip("cost measurement")
	}
	dir := t.TempDir()
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	s := pmxService(t, dir, "", pmxOn, a, b)
	pmxStart(t, s)
	selector := s.coreManager.Selector()
	for i := 0; i < 10000; i++ {
		if _, err := selector.Pick(context.Background(), "mixed", "provimux-test-model", pmxSessionOpts(fmt.Sprintf("provimux-test-session-%d", i)), []*coreauth.Auth{a, b}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := coreauth.ProvimuxAffinityCurrentPin(); err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	state, err := coreauth.ProvimuxAffinityCapture(selector, func(string, time.Time) (string, bool) { return "account", true }, time.Now())
	copied := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	start = time.Now()
	status := pmxWrite(s)
	total := time.Since(start)
	if status.LastError != "" || !status.InEffect {
		t.Fatalf("state %+v", status)
	}
	snapshot, _ := pmxPaths(t, s)
	info, _ := os.Stat(snapshot)
	t.Logf("10,000 sessions (%d captured): copy %s; whole snapshot (copy, encrypt, write, sync, rename) %s; file %d bytes",
		len(state.Sessions), copied, total, info.Size())
}

// Since 8.1.10 a binding belongs to the client key it was made for. The file names the key's scope
// only by a token under its own key; a restart puts a binding back only for a client key configured
// then, and counts the others.
func TestProvimuxAffinityClientKeys(t *testing.T) {
	dir := t.TempDir()
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	const other = "provimux-test-client-key-other"
	first := pmxService(t, dir, "", pmxOn, a, b)
	first.cfg.APIKeys = []string{pmxClientKey, other}
	pmxStart(t, first)
	kept := pmxBind(t, first, "provimux-test-kept", a, b)
	if _, err := first.coreManager.Selector().Pick(context.Background(), "mixed", "provimux-test-model", pmxSessionOptsOf(other, "provimux-test-gone"), []*coreauth.Auth{a, b}); err != nil {
		t.Fatal(err)
	}
	first.provimuxAffinityStop()
	snapshot, key := pmxPaths(t, first)
	data, _ := os.ReadFile(snapshot)
	plain, err := provimuxAffinityUnseal(pmxSecret(t, key), data)
	if err != nil {
		t.Fatal(err)
	}
	for _, clientKey := range []string{pmxClientKey, other} {
		if bytes.Contains(plain, []byte(cliproxysession.CallerScope(clientKey))) || bytes.Contains(plain, []byte(clientKey)) {
			t.Fatalf("the plaintext holds the scope or the key of %q", clientKey)
		}
	}
	second := pmxService(t, dir, "", pmxOn, a, b) // only pmxClientKey is configured now
	status := pmxStart(t, second)
	if status.RestoredAtStart == nil || status.RestoredAtStart.Sessions != 1 || status.RestoredAtStart.UnknownScopes != 1 {
		t.Fatalf("restored %+v, want one binding back and one of a key no longer here", status.RestoredAtStart)
	}
	if id, state := pmxBound(second, "provimux-test-kept"); state != "bound" || id != kept {
		t.Fatalf("the configured key's binding: %s (%s), want %s", id, state, kept)
	}
	affinity, _ := second.coreManager.Selector().(*coreauth.SessionAffinitySelector)
	if _, state := affinity.ProvimuxLookupAffinityInScope("mixed", "provimux-test-model", "provimux-test-gone", cliproxysession.CallerScope(other)); state != "unbound" {
		t.Fatalf("the removed key's binding came back (%s)", state)
	}
}
