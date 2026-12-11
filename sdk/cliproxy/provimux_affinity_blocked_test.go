package cliproxy

import (
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"

	log "github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

// Finding 11: in a directory that cannot be written, nothing is restored (the snapshot could
// never be replaced) and the state says why; with the switch off, the files that cannot be
// removed are named in the state.
func TestProvimuxAffinityReadOnlyDirectory(t *testing.T) {
	if runtime.GOOS == "windows" || os.Geteuid() == 0 {
		t.Skip("Unix permissions, not root")
	}
	dir := t.TempDir()
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	on := pmxService(t, dir, "", pmxOn, a, b)
	pmxStart(t, on)
	pmxBind(t, on, "provimux-test-session", a, b)
	pmxWrite(on)
	pmxEnd(on)
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chmod(dir, 0o700) }()
	for start := 1; start <= 2; start++ {
		s := pmxService(t, dir, "", pmxOn, a, b)
		status := pmxStart(t, s)
		s.provimuxAffinityStop()
		if status.InEffect || status.Reason != provimuxReasonNotWritable || status.RestoredAtStart != nil {
			t.Fatalf("start %d: state %+v", start, status)
		}
		if _, state := pmxBound(s, "provimux-test-session"); state == "bound" {
			t.Fatalf("start %d restored from a directory it cannot write", start)
		}
	}
	off := pmxService(t, dir, "", pmxBool(false), a, b)
	status := pmxStart(t, off)
	off.provimuxAffinityStop()
	if status.Reason != provimuxReasonSwitchOff || !strings.Contains(status.LastError, "not removed") {
		t.Fatalf("state %+v", status)
	}
}

// A failed write (full disk) leaves the last good snapshot and no partial file; the next one
// succeeds.
func TestProvimuxAffinityFullDisk(t *testing.T) {
	dir := t.TempDir()
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	s := pmxService(t, dir, "", pmxOn, a, b)
	pmxStart(t, s)
	pmxBind(t, s, "provimux-test-session", a, b)
	pmxWrite(s)
	snapshot, _ := pmxPaths(t, s)
	good := pmxSum(t, snapshot)
	previous := provimuxAffinityWrite
	provimuxAffinityWrite = func(path string, data []byte, publish func(string) error) error {
		return fmt.Errorf("write %s: %w", path, syscall.ENOSPC)
	}
	defer func() { provimuxAffinityWrite = previous }()
	pmxBind(t, s, "provimux-test-later", a, b)
	if status := pmxWrite(s); !strings.Contains(status.LastError, "no space") || !status.InEffect {
		t.Fatalf("status %+v", status)
	}
	if pmxSum(t, snapshot) != good {
		t.Fatal("a failed write changed the last good snapshot")
	}
	provimuxAffinityWrite = previous
	if status := pmxWrite(s); status.LastError != "" || status.LastBindings != 2 {
		t.Fatalf("after the disk recovered: %+v", status)
	}
	entries, _ := os.ReadDir(dir)
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), ".") {
			t.Fatalf("temporary file left: %s", entry.Name())
		}
	}
}

// Case 4: two services of one store in one process: the second writes nothing while the first
// holds the store, and says so.
func TestProvimuxAffinityOneWriterPerStore(t *testing.T) {
	dir := t.TempDir()
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	first := pmxService(t, dir, "", pmxOn, a, b)
	pmxStart(t, first)
	pmxBind(t, first, "first", a, b)
	pmxWrite(first)
	second := pmxService(t, dir, "", pmxOn, a, b)
	pmxStart(t, second)
	pmxBind(t, second, "second", a, b)
	if status := pmxWrite(second); status.InEffect || status.Reason != provimuxReasonInUse {
		t.Fatalf("second: %+v", status)
	}
	snapshot, key := pmxPaths(t, first)
	if sessions := strings.Join(pmxSessions(t, snapshot, key), " "); strings.Contains(sessions, "second") {
		t.Fatalf("the second service wrote: %s", sessions)
	}
	first.provimuxAffinityStop()
	if status := pmxWrite(second); status.Reason != "" || !status.InEffect {
		t.Fatalf("second after the first stopped: %+v", status)
	}
	second.provimuxAffinityStop()
}

// Finding 2: a blocked state is logged when it or its detail changes, not at every 5 s check; once more when it
// clears. A minute of checks and a periodic write add no line.
func TestProvimuxAffinityWarnsOnce(t *testing.T) {
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	for _, state := range []string{"foreign-file", "in-use", "key-not-private", "directory-not-writable"} {
		t.Run(state, func(t *testing.T) {
			if state == "directory-not-writable" && (runtime.GOOS == "windows" || os.Geteuid() == 0) {
				t.Skip("Unix permissions, not root")
			}
			if state == "key-not-private" && runtime.GOOS == "windows" {
				t.Skip("no Unix owner")
			}
			dir := t.TempDir()
			s := pmxService(t, dir, "", nil, a, b)
			snapshot, _ := pmxPaths(t, s)
			var holder *Service
			var clear func()
			switch state {
			case "foreign-file":
				if err := os.WriteFile(snapshot, []byte("another program's file"), 0o600); err != nil {
					t.Fatal(err)
				}
				clear = func() { _ = os.Remove(snapshot) }
			case "in-use":
				holder = pmxService(t, dir, "", nil, a, b)
				pmxStart(t, holder)
				pmxWrite(holder)
				clear = func() { pmxEnd(holder) }
			case "key-not-private":
				earlier := pmxService(t, dir, "", nil, a, b)
				pmxStart(t, earlier)
				pmxWrite(earlier)
				pmxEnd(earlier)
				original := provimuxAffinityOwnedByUs
				provimuxAffinityOwnedByUs = func(fs.FileInfo) bool { return false }
				t.Cleanup(func() { provimuxAffinityOwnedByUs = original })
				clear = func() { provimuxAffinityOwnedByUs = original }
			case "directory-not-writable":
				if err := os.Chmod(dir, 0o500); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })
				clear = func() { _ = os.Chmod(dir, 0o700) }
			}
			hook := logtest.NewGlobal()
			defer hook.Reset()
			status := pmxStart(t, s)
			rt := s.provimuxAffinityRuntime()
			for i := 0; i < 12; i++ { // a minute of checks
				s.provimuxAffinityTick(rt, false)
			}
			s.provimuxAffinityTick(rt, true) // a periodic write
			if status = rt.currentStatus(); status.Reason != state {
				t.Fatalf("premise: state %+v", status)
			}
			if got := pmxAffinityLines(hook, log.WarnLevel); got != 1 {
				t.Fatalf("%d warnings over a start, 12 checks and a write; want 1", got)
			}
			clear()
			for i := 0; i < 3; i++ {
				s.provimuxAffinityTick(rt, i == 0)
			}
			if status = rt.currentStatus(); status.Reason != "" || !status.InEffect {
				t.Fatalf("not cleared: %+v", status)
			}
			cleared := 0
			for _, entry := range hook.AllEntries() {
				if entry.Level == log.InfoLevel && strings.HasPrefix(entry.Message, "session affinity: cleared") {
					cleared++
				}
			}
			if cleared != 1 || pmxAffinityLines(hook, log.WarnLevel) != 1 {
				t.Fatalf("after it cleared: %d cleared lines (want 1), %d warnings (want still 1)", cleared, pmxAffinityLines(hook, log.WarnLevel))
			}
			s.provimuxAffinityStop()
		})
	}
	// A detail that changes is a new state: logged again.
	t.Run("the detail changes", func(t *testing.T) {
		dir := t.TempDir()
		s := pmxService(t, dir, "", nil, a, b)
		snapshot, key := pmxPaths(t, s)
		if err := os.WriteFile(snapshot, []byte("another program's file"), 0o600); err != nil {
			t.Fatal(err)
		}
		hook := logtest.NewGlobal()
		defer hook.Reset()
		pmxStart(t, s)
		rt := s.provimuxAffinityRuntime()
		s.provimuxAffinityTick(rt, false)
		_ = os.Remove(snapshot)
		if err := os.WriteFile(key, []byte("another program's key"), 0o600); err != nil {
			t.Fatal(err)
		}
		for i := 0; i < 3; i++ {
			s.provimuxAffinityTick(rt, false)
		}
		if got := pmxAffinityLines(hook, log.WarnLevel); got != 2 {
			t.Fatalf("%d warnings for two foreign files one after the other; want 2", got)
		}
		s.provimuxAffinityStop()
	})
}

// Finding 3, the reviewer's reproduction: a gateway whose store moves, while running, to the path of another
// running gateway's store. The lock belongs to the path: the mover lets the old path's lock go, writes nothing at the
// new path while the other holds it (in-use), and with the setting false removes none of the other's files; a new
// gateway on the old path writes.
func TestProvimuxAffinityStoreMovedWhileRunning(t *testing.T) {
	dir := t.TempDir()
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	one, two := filepath.Join(dir, "one.db"), filepath.Join(dir, "two.db")
	mover := pmxService(t, dir, one, nil, a, b)
	pmxStart(t, mover)
	pmxBind(t, mover, "provimux-test-mover", a, b)
	if status := pmxWrite(mover); status.Reason != "" {
		t.Fatalf("premise: mover %+v", status)
	}
	resident := pmxService(t, dir, two, nil, a, b)
	pmxStart(t, resident)
	pmxBind(t, resident, "provimux-test-resident", a, b)
	if status := pmxWrite(resident); status.Reason != "" {
		t.Fatalf("premise: resident %+v", status)
	}
	residentSnapshot, residentKey := pmxSum(t, two+".affinity"), pmxSum(t, two+".affinity-key")

	moveTo := func(path string, persist *bool) {
		cfg := mover.currentConfig().CloneForRuntime()
		cfg.KVStore.Path = path
		cfg.Routing.SessionAffinityPersist = persist
		mover.cfgMu.Lock()
		mover.cfg = cfg
		mover.cfgMu.Unlock()
	}
	moveTo(two, nil)
	moved := pmxWrite(mover)
	if moved.InEffect || moved.Reason != provimuxReasonInUse {
		t.Fatalf("the mover at the resident's path: %+v", moved)
	}
	if pmxSum(t, two+".affinity") != residentSnapshot || pmxSum(t, two+".affinity-key") != residentKey {
		t.Fatal("the mover wrote the resident's store while the resident held its lock")
	}
	if sessions := strings.Join(pmxSessions(t, two+".affinity", two+".affinity-key"), " "); strings.Contains(sessions, "provimux-test-mover") {
		t.Fatalf("the resident's file holds the mover's sessions: %s", sessions)
	}

	// The old path's lock was let go: a new gateway there writes.
	fresh := pmxService(t, dir, one, nil, a, b)
	pmxStart(t, fresh)
	if status := pmxWrite(fresh); status.Reason != "" || !status.InEffect {
		t.Fatalf("a new gateway on the old path: %+v", status)
	}
	fresh.provimuxAffinityStop()

	// The setting false at the moved path: none of the resident's files goes.
	moveTo(two, pmxBool(false))
	off := pmxWrite(mover)
	if off.Reason != provimuxReasonSwitchOff || !strings.Contains(off.LastError, "locked by another") {
		t.Fatalf("the mover set to false: %+v", off)
	}
	if !pmxExists(two+".affinity") || !pmxExists(two+".affinity-key") || pmxSum(t, two+".affinity") != residentSnapshot {
		t.Fatal("the mover removed or changed the resident's files")
	}
	mover.provimuxAffinityStop()
	resident.provimuxAffinityStop()
}
