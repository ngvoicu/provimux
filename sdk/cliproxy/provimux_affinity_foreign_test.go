package cliproxy

import (
	"bytes"
	"crypto/sha256"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	bolt "go.etcd.io/bbolt"
)

// Findings 12 and 6: the files are named from the store's own path; two stores in one directory
// never share them, and two services never touch each other's files or stop each other's writer.
func TestProvimuxAffinityFilesBelongToTheirStore(t *testing.T) {
	SetProvimuxAffinitySnapshotInterval(40 * time.Millisecond)
	defer SetProvimuxAffinitySnapshotInterval(0)
	dir := t.TempDir()
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	one := pmxService(t, dir, filepath.Join(dir, "one.db"), pmxOn, a, b)
	two := pmxService(t, dir, filepath.Join(dir, "two.db"), pmxOn, a, b)
	oneSnapshot, oneKey := pmxPaths(t, one)
	twoSnapshot, twoKey := pmxPaths(t, two)
	if oneSnapshot != filepath.Join(dir, "one.db.affinity") || oneKey != filepath.Join(dir, "one.db.affinity-key") || twoSnapshot == oneSnapshot || twoKey == oneKey {
		t.Fatalf("paths %s %s %s %s", oneSnapshot, oneKey, twoSnapshot, twoKey)
	}
	pmxBind(t, one, "provimux-test-primer", a, b)
	if got := pmxBind(t, one, "provimux-test-session", a, b); got != b.ID {
		t.Fatalf("premise: on %s", got)
	}
	pmxStart(t, one)
	pmxStart(t, two)
	deadline := time.Now().Add(30 * time.Second)
	for !(pmxExists(oneSnapshot) && pmxExists(twoSnapshot)) {
		if time.Now().After(deadline) {
			t.Fatal("no periodic snapshots")
		}
		time.Sleep(10 * time.Millisecond)
	}
	// Stopping one ends its writer only: two keeps writing, its files stay.
	one.provimuxAffinityStop()
	twoRT, _ := provimuxAffinityRuntimes.Load(two)
	before := twoRT.(*provimuxAffinityRuntime).currentStatus().LastWrittenAt
	// Two's next periodic write is an event: wait for it, with a bound only a stopped writer reaches (a fixed
	// sleep failed 2 times in 50 on a loaded machine).
	for limit := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
		if after := twoRT.(*provimuxAffinityRuntime).currentStatus().LastWrittenAt; after != nil && before != nil && after.After(*before) {
			break
		}
		if time.Now().After(limit) {
			t.Fatal("stopping one service stopped the other's writer")
		}
	}
	two.provimuxAffinityStop()
	for _, path := range []string{oneSnapshot, oneKey, twoSnapshot, twoKey} {
		if !pmxExists(path) {
			t.Fatalf("%s is gone", path)
		}
	}
	// Each store restores its own: two's snapshot holds no binding of one.
	fresh := pmxService(t, dir, filepath.Join(dir, "two.db"), pmxOn, a, b)
	if status := pmxStart(t, fresh); status.RestoredAtStart == nil || status.RestoredAtStart.Sessions != 0 {
		t.Fatalf("two restored %+v (%s)", status.RestoredAtStart, status.StartNote)
	}
	fresh.provimuxAffinityStop()
	again := pmxService(t, dir, filepath.Join(dir, "one.db"), pmxOn, a, b)
	if status := pmxStart(t, again); status.RestoredAtStart == nil || status.RestoredAtStart.Sessions != 2 {
		t.Fatalf("one restored %+v (%s)", status.RestoredAtStart, status.StartNote)
	}
	again.provimuxAffinityStop()
}

// Finding 12 and case 1 of the third review: ours means it authenticates. Anything else at our
// two names (another program's database, a file that merely begins with our header, a key of the
// right length with a wrong check value, a damaged snapshot of ours, one without its key or under
// another key, a link, a directory) is never replaced or removed, nothing is written or restored,
// and the state says so; with the switch on and off.
func TestProvimuxAffinityLeavesForeignFilesAlone(t *testing.T) {
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	bboltAt := func(t *testing.T, path string) {
		db, err := bolt.Open(path, 0o600, &bolt.Options{Timeout: time.Second})
		if err != nil {
			t.Fatal(err)
		}
		if errUpdate := db.Update(func(tx *bolt.Tx) error {
			bucket, errBucket := tx.CreateBucketIfNotExists([]byte("provimux-test"))
			if errBucket != nil {
				return errBucket
			}
			return bucket.Put([]byte("sentinel"), []byte("still here"))
		}); errUpdate != nil {
			t.Fatal(errUpdate)
		}
		_ = db.Close()
	}
	// An earlier run of ours, then whatever the case puts at one name.
	ours := func(t *testing.T, dir string) {
		earlier := pmxService(t, dir, "", pmxOn, a, b)
		pmxStart(t, earlier)
		pmxBind(t, earlier, "provimux-test-session", a, b)
		pmxWrite(earlier)
		pmxEnd(earlier)
	}
	type fixture struct {
		name    string
		prepare func(t *testing.T, dir, snapshot, key string) string // returns the path left alone
	}
	fixtures := []fixture{
		{"bbolt at the snapshot's name", func(t *testing.T, dir, snapshot, key string) string { bboltAt(t, snapshot); return snapshot }},
		{"bbolt at the key's name", func(t *testing.T, dir, snapshot, key string) string { bboltAt(t, key); return key }},
		{"a file that begins with our snapshot header", func(t *testing.T, dir, snapshot, key string) string {
			_ = os.WriteFile(snapshot, []byte(provimuxAffinityMagic+"Notes for my independent fixture format\n"), 0o644)
			return snapshot
		}},
		{"a file that begins with our key header, of the wrong length", func(t *testing.T, dir, snapshot, key string) string {
			_ = os.WriteFile(key, []byte(provimuxAffinityKeyMagic+"Unrelated fixture"), 0o600)
			return key
		}},
		{"a key of the right format and length with a wrong check value", func(t *testing.T, dir, snapshot, key string) string {
			content := provimuxAffinityKeyBytes(bytes.Repeat([]byte("z"), provimuxAffinityKeySize))
			content[len(content)-1] ^= 1
			_ = os.WriteFile(key, content, 0o600)
			return key
		}},
		{"a damaged snapshot of ours (one bit)", func(t *testing.T, dir, snapshot, key string) string {
			ours(t, dir)
			data, _ := os.ReadFile(snapshot)
			data[len(data)/2] ^= 1
			_ = os.WriteFile(snapshot, data, 0o600)
			return snapshot
		}},
		{"a truncated snapshot of ours", func(t *testing.T, dir, snapshot, key string) string {
			ours(t, dir)
			data, _ := os.ReadFile(snapshot)
			_ = os.WriteFile(snapshot, data[:len(data)-1], 0o600)
			return snapshot
		}},
		{"a snapshot of ours without its key", func(t *testing.T, dir, snapshot, key string) string {
			ours(t, dir)
			_ = os.Remove(key)
			return snapshot
		}},
		{"a snapshot under another installation's key", func(t *testing.T, dir, snapshot, key string) string {
			ours(t, dir)
			_ = os.Remove(key)
			if _, err := provimuxAffinityMakeKey(key); err != nil {
				t.Fatal(err)
			}
			return snapshot
		}},
		{"a link at the snapshot's name", func(t *testing.T, dir, snapshot, key string) string {
			target := filepath.Join(dir, "elsewhere")
			_ = os.WriteFile(target, []byte(provimuxAffinityMagic+"not really"), 0o600)
			_ = os.Symlink(target, snapshot)
			return snapshot
		}},
		{"a directory at the snapshot's name", func(t *testing.T, dir, snapshot, key string) string {
			_ = os.Mkdir(snapshot, 0o700)
			_ = os.WriteFile(filepath.Join(snapshot, "inside"), []byte("x"), 0o600)
			return snapshot
		}},
	}
	describe := func(path string) string {
		info, err := os.Lstat(path)
		if err != nil {
			return "absent"
		}
		if info.IsDir() {
			entries, _ := os.ReadDir(path)
			return fmt.Sprintf("dir %d", len(entries))
		}
		if info.Mode()&fs.ModeSymlink != 0 {
			target, _ := os.Readlink(path)
			return "link " + target
		}
		data, _ := os.ReadFile(path)
		return fmt.Sprintf("file %x", sha256.Sum256(data))
	}
	for _, f := range fixtures {
		for _, persist := range []*bool{pmxOn, pmxBool(false)} {
			t.Run(fmt.Sprintf("%s, setting %v", f.name, *persist), func(t *testing.T) {
				dir := t.TempDir()
				probe := pmxService(t, dir, "", persist, a, b)
				snapshot, key := pmxPaths(t, probe)
				foreign := f.prepare(t, dir, snapshot, key)
				other := key
				if foreign == key {
					other = snapshot
				}
				before, otherBefore := describe(foreign), describe(other)
				s := pmxService(t, dir, "", persist, a, b)
				pmxBind(t, s, "provimux-test-later", a, b)
				status := pmxStart(t, s)
				status2 := pmxWrite(s)
				s.provimuxAffinityStop()
				if after := describe(foreign); after != before {
					t.Fatalf("%s changed: %s -> %s", foreign, before, after)
				}
				if f.name == "bbolt at the snapshot's name" || f.name == "bbolt at the key's name" {
					db, err := bolt.Open(foreign, 0o600, &bolt.Options{Timeout: time.Second, ReadOnly: true})
					if err != nil {
						t.Fatalf("no longer bbolt: %v", err)
					}
					_ = db.Close()
				}
				if *persist {
					if status.InEffect || status.Reason != provimuxReasonForeignFile || status2.Reason != provimuxReasonForeignFile || !strings.Contains(status.Detail, foreign) || !strings.Contains(status.Detail, "remove it by hand") {
						t.Fatalf("state %+v / %+v", status, status2)
					}
					if status.RestoredAtStart != nil {
						t.Fatalf("restored %+v", status.RestoredAtStart)
					}
					if after := describe(other); after != otherBefore {
						t.Fatalf("%s changed beside a file that is not ours: %s -> %s", other, otherBefore, after)
					}
				}
			})
		}
	}
}

// Case 1: temporary files beside the snapshot are removed only when they are ours (they
// authenticate under our key), and only in our own directory: a neighbour whose name differs by a
// glob character keeps its files.
func TestProvimuxAffinityTemporaryFiles(t *testing.T) {
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	parent := t.TempDir()
	literal, neighbour := filepath.Join(parent, "cache[1]"), filepath.Join(parent, "cache1")
	var authenticated, partial, neighbours string
	for _, dir := range []string{literal, neighbour} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		s := pmxService(t, dir, "", pmxOn, a, b)
		pmxStart(t, s)
		pmxBind(t, s, "provimux-test-session", a, b)
		pmxWrite(s)
		pmxEnd(s)
		snapshot, _ := pmxPaths(t, s)
		data, _ := os.ReadFile(snapshot)
		whole := filepath.Join(dir, ".kv.db.affinity.tmp-crashed-whole")
		_ = os.WriteFile(whole, data, 0o600)
		if dir == literal {
			authenticated = whole
			partial = filepath.Join(dir, ".kv.db.affinity.tmp-crashed-partial")
			_ = os.WriteFile(partial, data[:len(data)/2], 0o600)
		} else {
			neighbours = whole
		}
	}
	off := pmxService(t, literal, "", pmxBool(false), a, b)
	pmxStart(t, off)
	off.provimuxAffinityStop()
	if pmxExists(authenticated) {
		t.Fatal("our own complete temporary file was not removed")
	}
	if !pmxExists(partial) {
		t.Fatal("a temporary file that does not authenticate was removed")
	}
	if !pmxExists(neighbours) {
		t.Fatal("a neighbour directory's file was removed")
	}
}

// Finding 9 and case 3: the key is made 0600; a key we own with a wider mode is set to 0600 and
// the state says so; a key owned by another user is not used. Access control lists are not
// inspected (the README says so).
func TestProvimuxAffinityKeyIsPrivate(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix modes")
	}
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	dir := t.TempDir()
	s := pmxService(t, dir, "", pmxOn, a, b)
	pmxStart(t, s)
	pmxBind(t, s, "provimux-test-primer", a, b)
	pmxBind(t, s, "provimux-test-session", a, b)
	pmxWrite(s)
	pmxEnd(s)
	snapshot, key := pmxPaths(t, s)
	for _, path := range []string{snapshot, key} {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", path, info, err)
		}
	}
	if data, _ := os.ReadFile(key); len(data) != len(provimuxAffinityKeyMagic)+provimuxAffinityKeySize+provimuxAffinityKeyCheck {
		t.Fatalf("key of %d bytes", len(data))
	}

	if err := os.Chmod(key, 0o644); err != nil {
		t.Fatal(err)
	}
	repaired := pmxService(t, dir, "", pmxOn, a, b)
	status := pmxStart(t, repaired)
	repaired.provimuxAffinityStop()
	if info, _ := os.Stat(key); info.Mode().Perm() != 0o600 || !strings.Contains(status.KeyNote, "set to 0600") || status.RestoredAtStart == nil || status.RestoredAtStart.Sessions != 2 {
		t.Fatalf("mode %v, state %+v", info.Mode().Perm(), status)
	}

	previous := provimuxAffinityOwnedByUs
	provimuxAffinityOwnedByUs = func(fs.FileInfo) bool { return false }
	defer func() { provimuxAffinityOwnedByUs = previous }()
	written := pmxSum(t, snapshot)
	other := pmxService(t, dir, "", pmxOn, a, b)
	status = pmxStart(t, other)
	pmxBind(t, other, "provimux-test-later", a, b)
	pmxWrite(other)
	other.provimuxAffinityStop()
	if status.InEffect || status.Reason != provimuxReasonKeyPrivate || status.RestoredAtStart != nil {
		t.Fatalf("state %+v", status)
	}
	if id, state := pmxBound(other, "provimux-test-session"); state == "bound" {
		t.Fatalf("restored with another user's key (%s)", id)
	}
	if pmxSum(t, snapshot) != written {
		t.Fatal("written with another user's key")
	}
}

// Note 6: a temporary file a process left when it ended mid-write is removed at the next start, when it
// authenticates; another program's file of that name stays.
func TestProvimuxAffinityStartRemovesCutShortWrite(t *testing.T) {
	dir := t.TempDir()
	a, b := pmxClaude("provimux-test-a.json", "acc-a"), pmxClaude("provimux-test-b.json", "acc-b")
	earlier := pmxService(t, dir, "", nil, a, b)
	pmxStart(t, earlier)
	pmxBind(t, earlier, "provimux-test-session", a, b)
	pmxWrite(earlier)
	snapshot, key := pmxPaths(t, earlier)
	pmxEnd(earlier)
	data, err := os.ReadFile(snapshot)
	if err != nil {
		t.Fatal(err)
	}
	ours := filepath.Join(dir, "."+filepath.Base(snapshot)+".tmp-1234567")
	foreign := filepath.Join(dir, "."+filepath.Base(snapshot)+".tmp-7654321")
	if errWrite := os.WriteFile(ours, data, 0o600); errWrite != nil { // a complete write that never got renamed
		t.Fatal(errWrite)
	}
	if errWrite := os.WriteFile(foreign, []byte("another program's file"), 0o600); errWrite != nil {
		t.Fatal(errWrite)
	}
	s := pmxService(t, dir, "", nil, a, b)
	status := pmxStart(t, s)
	if !status.InEffect || status.RestoredAtStart == nil || status.RestoredAtStart.Sessions != 1 {
		t.Fatalf("state %+v", status)
	}
	if pmxExists(ours) {
		t.Fatal("the temporary file a cut-short write left is still there after the start")
	}
	if !pmxExists(foreign) || !pmxExists(key) || !pmxExists(snapshot) {
		t.Fatal("the start removed a file it should have kept")
	}
	s.provimuxAffinityStop()
}
