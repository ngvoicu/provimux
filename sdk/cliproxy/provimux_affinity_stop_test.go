package cliproxy

import (
	"strings"
	"sync"
	"testing"
	"time"
)

// Finding 13: the snapshot stays after a restore, so a second crash before the next write
// restores it again; the next write replaces it.
func TestProvimuxAffinitySecondCrashRestoresAgain(t *testing.T) {
	dir := t.TempDir()
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	s := pmxService(t, dir, "", pmxOn, a, b)
	pmxStart(t, s)
	pmxBind(t, s, "provimux-test-primer", a, b)
	bound := pmxBind(t, s, "provimux-test-session", a, b)
	pmxWrite(s)
	pmxEnd(s)
	snapshot, _ := pmxPaths(t, s)
	written := pmxSum(t, snapshot)
	for start := 1; start <= 2; start++ {
		// A crash: no stop. The next process starts from the same snapshot.
		next := pmxService(t, dir, "", pmxOn, a, b)
		status := pmxStart(t, next)
		if status.RestoredAtStart == nil || status.RestoredAtStart.Sessions != 2 {
			t.Fatalf("start %d restored %+v (%s)", start, status.RestoredAtStart, status.StartNote)
		}
		if id, state := pmxBound(next, "provimux-test-session"); state != "bound" || id != bound {
			t.Fatalf("start %d: bound to %s (%s), was %s", start, id, state, bound)
		}
		if pmxSum(t, snapshot) != written {
			t.Fatalf("start %d changed the snapshot", start)
		}
		pmxEnd(next)
	}
	later := pmxService(t, dir, "", pmxOn, a, b)
	pmxStart(t, later)
	pmxBind(t, later, "provimux-test-new", a, b)
	pmxWrite(later)
	later.provimuxAffinityStop()
	if pmxSum(t, snapshot) == written {
		t.Fatal("the next write did not replace the snapshot")
	}
}

// The stop has a deadline on a stalled disk, and the state is read without waiting on the disk.
func TestProvimuxAffinityStopDeadline(t *testing.T) {
	dir := t.TempDir()
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	s := pmxService(t, dir, "", pmxOn, a, b)
	pmxBind(t, s, "provimux-test-session", a, b)
	pmxStart(t, s)
	release, written := make(chan struct{}), make(chan struct{})
	previous := provimuxAffinityWrite
	provimuxAffinityWrite = func(path string, data []byte, publish func(string) error) error {
		defer close(written)
		<-release
		return previous(path, data, publish)
	}
	defer func() { provimuxAffinityWrite = previous }()
	// The abandoned write finishes before the test's directory is removed.
	defer func() { close(release); <-written }()
	start := time.Now()
	stopped := make(chan struct{})
	rt := s.provimuxAffinityRuntime()
	go func() { s.provimuxAffinityStop(); close(stopped) }()
	time.Sleep(100 * time.Millisecond)
	readStart := time.Now()
	_ = rt.currentStatus()
	if read := time.Since(readStart); read > 50*time.Millisecond {
		t.Fatalf("the state read waited %s on the disk", read)
	}
	<-stopped
	if took := time.Since(start); took > provimuxAffinityStopDeadline+500*time.Millisecond {
		t.Fatalf("the stop took %s on a stalled disk", took)
	}
}

// Case 4 of the third review, in one process: a stop gave up on a stalled write; a successor
// service of the same store starts, binds, writes and stops; then the stalled write is released.
// It never lands: the successor's file stands (or, while the old writer still held the store, the
// last one written before it). The successor's state says in-use while it waits.
func TestProvimuxAffinityGivenUpWriteNeverLands(t *testing.T) {
	dir := t.TempDir()
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	s := pmxService(t, dir, "", pmxOn, a, b)
	pmxStart(t, s)
	pmxBind(t, s, "original", a, b)
	pmxWrite(s)
	pmxBind(t, s, "first-service-only", a, b)
	snapshot, key := pmxPaths(t, s)
	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	previous := provimuxAffinityWrite
	provimuxAffinityWrite = func(path string, data []byte, publish func(string) error) error {
		first := false
		once.Do(func() { first = true })
		if !first {
			return previous(path, data, publish)
		}
		close(entered)
		<-release
		defer close(finished)
		return previous(path, data, publish)
	}
	defer func() { provimuxAffinityWrite = previous }()
	ended := make(chan struct{})
	go func() { s.provimuxAffinityStop(); close(ended) }()
	<-entered
	<-ended

	next := pmxService(t, dir, "", pmxOn, a, b)
	status := pmxStart(t, next)
	pmxBind(t, next, "new-service-only", a, b)
	waiting := pmxWrite(next)
	next.provimuxAffinityStop()
	if status.RestoredAtStart == nil || waiting.Reason != provimuxReasonInUse || waiting.InEffect {
		t.Fatalf("successor: start %+v, write %+v", status, waiting)
	}
	close(release)
	<-finished
	if sessions := strings.Join(pmxSessions(t, snapshot, key), " "); strings.Contains(sessions, "first-service-only") {
		t.Fatalf("the given-up write landed: %s", sessions)
	}
	// The store is free again: the next service writes.
	third := pmxService(t, dir, "", pmxOn, a, b)
	pmxStart(t, third)
	pmxBind(t, third, "third-service", a, b)
	if written := pmxWrite(third); written.Reason != "" || written.LastError != "" {
		t.Fatalf("third: %+v", written)
	}
	third.provimuxAffinityStop()
	sessions := strings.Join(pmxSessions(t, snapshot, key), " ")
	if !strings.Contains(sessions, "third-service") || strings.Contains(sessions, "first-service-only") {
		t.Fatalf("sessions %s", sessions)
	}
}
