package cliproxy

import (
	"context"
	"io/fs"
	"strings"
	"sync"
	"testing"

	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Finding 2 and case 2: a login replaced by another account's while running. The uninterrupted
// process keeps the conversation on the auth ID (now the other account); the snapshot leaves out
// every binding of that auth ID for the rest of the run, those made after the replacement too.
func TestProvimuxAffinityLoginReplacedWhileRunning(t *testing.T) {
	dir := t.TempDir()
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	s := pmxService(t, dir, "", pmxOn, a, b)
	pmxStart(t, s)
	if got := pmxBind(t, s, "provimux-test-on-a", a, b); got != a.ID {
		t.Fatalf("premise: on %s", got)
	}
	if got := pmxBind(t, s, "provimux-test-session", a, b); got != b.ID {
		t.Fatalf("premise: on %s", got)
	}
	replaced := pmxClaude(b.ID, "acc-c")
	if _, err := s.coreManager.Update(context.Background(), replaced); err != nil {
		t.Fatal(err)
	}
	if id, state := pmxBound(s, "provimux-test-session"); state != "bound" || id != b.ID {
		t.Fatalf("premise: upstream keeps %s (%s)", id, state)
	}
	s.provimuxAffinityTick(s.provimuxAffinityRuntime(), false) // the check that sees the replacement
	pmxBind(t, s, "provimux-test-after", replaced)
	rt := s.provimuxAffinityRuntime()
	s.provimuxAffinityStop()
	if status := rt.currentStatus(); status.LeftOut != 2 || status.LastBindings != 1 {
		t.Fatalf("state %+v", status)
	}
	next := pmxService(t, dir, "", pmxOn, a, replaced)
	pmxStart(t, next)
	defer next.provimuxAffinityStop()
	for _, session := range []string{"provimux-test-session", "provimux-test-after"} {
		if id, state := pmxBound(next, session); state == "bound" {
			t.Fatalf("%s came back on %s", session, id)
		}
	}
	if id, state := pmxBound(next, "provimux-test-on-a"); state != "bound" || id != a.ID {
		t.Fatalf("a's conversation: %s (%s)", id, state)
	}
}

// Case 2 of the third review, the paths it found: the replacement between the identity check and
// the write's own read of the accounts; a login added after the last check and replaced before
// the first that sees it; an old request completing after the replacement was seen; and, beside
// them, an account whose identity could not be read at one check, and one missing at one check.
// In each the old account's conversation never comes back on another account.
func TestProvimuxAffinityLoginRotationGaps(t *testing.T) {
	for _, scenario := range []string{"between the check and the write", "new login replaced before its first check", "old request completes after the replacement was seen", "identity unreadable at one check", "account missing at one check"} {
		t.Run(scenario, func(t *testing.T) {
			dir := t.TempDir()
			a, b := pmxClaude("A", "acc-a"), pmxClaude("B", "acc-b")
			c := pmxClaude(b.ID, "acc-c")
			s := pmxService(t, dir, "", pmxOn, a)
			register := func(auth *coreauth.Auth) {
				if _, err := s.coreManager.Register(context.Background(), auth); err != nil {
					t.Fatal(err)
				}
			}
			update := func(auth *coreauth.Auth) {
				if _, err := s.coreManager.Update(context.Background(), auth); err != nil {
					t.Fatal(err)
				}
			}
			if scenario != "new login replaced before its first check" {
				register(b)
			}
			pmxStart(t, s)
			if scenario == "new login replaced before its first check" {
				register(b)
			} else {
				pmxWrite(s)
			}
			pmxBind(t, s, "prime", a, b)
			if got := pmxBind(t, s, "old-session", a, b); got != b.ID {
				t.Fatalf("premise: on %s", got)
			}
			rt := s.provimuxAffinityRuntime()
			switch scenario {
			case "between the check and the write":
				// The replacement lands inside the write, after its key check.
				original := provimuxAffinityOwnedByUs
				var once sync.Once
				provimuxAffinityOwnedByUs = func(info fs.FileInfo) bool { once.Do(func() { update(c) }); return original(info) }
				pmxWrite(s)
				provimuxAffinityOwnedByUs = original
			case "new login replaced before its first check":
				update(c)
				pmxWrite(s)
			case "old request completes after the replacement was seen":
				update(c)
				s.provimuxAffinityTick(rt, false)
				s.coreManager.Selector().(*coreauth.SessionAffinitySelector).OnResult(coreauth.Result{AuthID: b.ID, Provider: "mixed", Model: "provimux-test-model", Success: true, Options: pmxSessionOpts("old-session")})
				pmxWrite(s)
			case "identity unreadable at one check":
				unreadable := pmxClaude(b.ID, "")
				update(unreadable)
				s.provimuxAffinityTick(rt, false)
				update(b)
				pmxWrite(s)
				c = b // the same account again: still left out
			case "account missing at one check":
				s.coreManager.Remove(context.Background(), b.ID)
				s.provimuxAffinityTick(rt, false)
				register(b)
				pmxWrite(s)
				c = b
			}
			pmxEnd(s)
			next := pmxService(t, dir, "", pmxOn, a, c)
			status := pmxStart(t, next)
			if id, state := pmxBound(next, "old-session"); state == "bound" {
				t.Fatalf("the old conversation came back on %s (%s); restored %+v", id, state, status.RestoredAtStart)
			}
		})
	}
}

// A login replaced while stopped gets nothing.
func TestProvimuxAffinityLoginReplacedWhileStopped(t *testing.T) {
	dir := t.TempDir()
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	first := pmxService(t, dir, "", pmxOn, a, b)
	pmxStart(t, first)
	pmxBind(t, first, "provimux-test-primer", a, b)
	if got := pmxBind(t, first, "provimux-test-session", a, b); got != b.ID {
		t.Fatalf("premise: on %s", got)
	}
	pmxWrite(first)
	pmxEnd(first)
	replaced := pmxClaude(b.ID, "acc-other")
	second := pmxService(t, dir, "", pmxOn, a, replaced)
	status := pmxStart(t, second)
	defer second.provimuxAffinityStop()
	if status.RestoredAtStart == nil || status.RestoredAtStart.UnknownAccounts != 1 {
		t.Fatalf("restored %+v", status.RestoredAtStart)
	}
	if id, state := pmxBound(second, "provimux-test-session"); state == "bound" && id == b.ID {
		t.Fatal("the replaced login got the old account's binding")
	}
}

// Finding 4: a Claude login whose file holds no account ids at the start; upstream fills them in memory at its first
// request (and saves them to the login file). An identity appearing where there was none is a change like any other:
// the login's bindings are left out for the rest of the run, those made after the ids appeared included, because the
// file may now be another account's. From the next start, with the ids in the file, its conversations are kept.
func TestProvimuxAffinityIdentityAfterStart(t *testing.T) {
	dir := t.TempDir()
	a := pmxClaude("provimux-test-a.json", "acc-a")
	filled := pmxClaude("provimux-test-b.json", "acc-b")
	s := pmxService(t, dir, "", nil, a, pmxNoIDs("provimux-test-b.json"))
	pmxStart(t, s)
	rt := s.provimuxAffinityRuntime()
	pmxBindOn(t, s, "provimux-test-before", pmxNoIDs("provimux-test-b.json"), a, pmxNoIDs("provimux-test-b.json"))
	if _, err := s.coreManager.Update(context.Background(), filled); err != nil { // the first request fills the ids
		t.Fatal(err)
	}
	s.provimuxAffinityTick(rt, false) // the next check sees them: a change
	pmxBindOn(t, s, "provimux-test-after", filled, a, filled)
	status := pmxWrite(s)
	snapshot, key := pmxPaths(t, s)
	written := " " + strings.Join(pmxSessions(t, snapshot, key), " ") + " "
	if strings.Contains(written, " header:provimux-test-before ") || strings.Contains(written, " header:provimux-test-after ") {
		t.Fatalf("a binding of the login whose ids appeared during the run is written (%+v): %s", status, written)
	}
	if status.LeftOut < 2 {
		t.Fatalf("the left-out bindings are not counted as unverified: %+v", status)
	}
	s.provimuxAffinityStop()

	// The next start, the ids in the login file: bindings made in this run are kept and come back.
	next := pmxService(t, dir, "", nil, a, filled)
	pmxStart(t, next)
	pmxBindOn(t, next, "provimux-test-next-run", filled, a, filled)
	pmxWrite(next)
	next.provimuxAffinityStop()
	third := pmxService(t, dir, "", nil, a, filled)
	pmxStart(t, third)
	if id, state := pmxBound(third, "provimux-test-next-run"); state != "bound" || id != filled.ID {
		t.Fatalf("a conversation of the run after the ids were saved: %s (%s), want %s", id, state, filled.ID)
	}
	third.provimuxAffinityStop()
}

// Finding 4, the reviewer's nine paths: B starts without ids (vendor account acc-b) and holds old-session; then, per
// path, its ids appear, or another account's login (acc-c) takes the file. After a restart old-session may come back
// only to acc-b, never to another account. The three paths that "no identity, then one" reopened are marked; the
// other six stay closed.
func TestProvimuxAffinityReplacedLoginPaths(t *testing.T) {
	type tools struct {
		s      *Service
		b      *coreauth.Auth
		update func(*coreauth.Auth)
		touch  func() // the answer of old-session on B ends now
		check  func() // a 5 s check
	}
	for _, path := range []struct {
		name  string
		run   func(t *testing.T, x tools)
		after string // the account of B at the restart
	}{
		{"ids of the same account appear, the conversation not used again", func(t *testing.T, x tools) {
			x.update(pmxClaude("B", "acc-b"))
			x.check()
		}, "acc-b"},
		{"ids of the same account appear, its request completes after the check", func(t *testing.T, x tools) {
			x.update(pmxClaude("B", "acc-b"))
			x.check()
			x.touch()
		}, "acc-b"},
		{"replaced by another account's login with ids, the conversation not used again", func(t *testing.T, x tools) {
			x.update(pmxClaude("B", "acc-c"))
			x.check()
		}, "acc-c"},
		{"reopened 1: replaced by another account's login with ids, the old request completes after the check", func(t *testing.T, x tools) {
			x.update(pmxClaude("B", "acc-c"))
			x.check()
			x.touch()
		}, "acc-c"},
		{"replaced by another account's login with ids, the old request completes before the check", func(t *testing.T, x tools) {
			x.update(pmxClaude("B", "acc-c"))
			x.touch()
			x.check()
		}, "acc-c"},
		{"replaced inside the write (between its two reads of the accounts)", func(t *testing.T, x tools) {
			original := provimuxAffinityOwnedByUs
			var once sync.Once
			provimuxAffinityOwnedByUs = func(f fs.FileInfo) bool {
				once.Do(func() { x.update(pmxClaude("B", "acc-c")) })
				return original(f)
			}
			defer func() { provimuxAffinityOwnedByUs = original }()
			pmxWrite(x.s)
		}, "acc-c"},
		{"ids appear (acc-b), then replaced by acc-c", func(t *testing.T, x tools) {
			x.update(pmxClaude("B", "acc-b"))
			x.check()
			x.touch()
			x.update(pmxClaude("B", "acc-c"))
			x.check()
			x.touch()
		}, "acc-c"},
		{"reopened 2: ids appear and are replaced between two checks (acc-b never seen)", func(t *testing.T, x tools) {
			x.update(pmxClaude("B", "acc-b"))
			x.touch()
			x.update(pmxClaude("B", "acc-c"))
			x.check()
			x.touch()
		}, "acc-c"},
		{"reopened 3: replaced by another login without ids, whose ids appear at its first request", func(t *testing.T, x tools) {
			x.update(pmxNoIDs("B")) // acc-c's login, no ids yet
			x.check()
			x.update(pmxClaude("B", "acc-c")) // its first request filled them
			x.check()
			x.touch() // an answer of the old account still in flight
		}, "acc-c"},
	} {
		t.Run(path.name, func(t *testing.T) {
			dir := t.TempDir()
			a, b := pmxClaude("A", "acc-a"), pmxNoIDs("B")
			s := pmxService(t, dir, "", nil, a, b)
			pmxStart(t, s)
			pmxWrite(s)
			pmxBindOn(t, s, "old-session", b, a, b)
			x := tools{s: s, b: b,
				update: func(auth *coreauth.Auth) {
					if _, err := s.coreManager.Update(context.Background(), auth); err != nil {
						t.Fatal(err)
					}
				},
				touch: func() {
					s.coreManager.Selector().(*coreauth.SessionAffinitySelector).OnResult(coreauth.Result{AuthID: b.ID, Provider: "mixed",
						Model: "provimux-test-model", Success: true, Options: pmxSessionOpts("old-session")})
				},
				check: func() { s.provimuxAffinityTick(s.provimuxAffinityRuntime(), false) },
			}
			path.run(t, x)
			pmxWrite(s)
			pmxEnd(s)
			next := pmxService(t, dir, "", nil, pmxClaude("A", "acc-a"), pmxClaude("B", path.after))
			pmxStart(t, next)
			id, state := pmxBound(next, "old-session")
			if state != "bound" {
				return
			}
			auth, _ := next.coreManager.GetByID(id)
			if account, _ := auth.Metadata["account_uuid"].(string); account != "acc-b" {
				t.Fatalf("old-session, last answered by acc-b, came back on %s", account)
			}
		})
	}
}
