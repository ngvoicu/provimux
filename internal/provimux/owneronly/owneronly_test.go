package owneronly

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func mode(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

func write(t *testing.T, path string, perm os.FileMode) {
	t.Helper()
	if err := os.WriteFile(path, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, perm); err != nil {
		t.Fatal(err)
	}
}

// Only the files Provimux writes are tightened; an unrelated file (a 0755 helper, a 0644 note), the folder itself,
// subfolders and symlinks keep their modes.
func TestAuthFilesTightensOnlyProvimuxFiles(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file modes")
	}
	dir := filepath.Join(t.TempDir(), "auths")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	ours := map[string]os.FileMode{"claude-a.json": 0o644, "codex-b.JSON": 0o664, "kv.db": 0o644, "kv.db.affinity": 0o640,
		"kv.db.affinity-key": 0o644, "provimux-answered.v1": 0o644, "already.json": 0o600}
	for name, perm := range ours {
		write(t, filepath.Join(dir, name), perm)
	}
	others := map[string]os.FileMode{"helper.sh": 0o755, "notes.txt": 0o644, "kv.db.bak": 0o644}
	for name, perm := range others {
		write(t, filepath.Join(dir, name), perm)
	}
	if err := os.Mkdir(filepath.Join(dir, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(dir, "sub", "deep.json"), 0o644)
	outside := filepath.Join(t.TempDir(), "outside.json")
	write(t, outside, 0o644)
	if err := os.Symlink(outside, filepath.Join(dir, "link.json")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(dir, 0o755); err != nil {
		t.Fatal(err)
	}

	changed, err := AuthFiles(dir)
	if err != nil || changed != 6 {
		t.Fatalf("changed %d, err %v; want 6, nil", changed, err)
	}
	for name := range ours {
		if got := mode(t, filepath.Join(dir, name)); got != 0o600 {
			t.Errorf("%s: %04o, want 0600", name, got)
		}
	}
	for name, perm := range others {
		if got := mode(t, filepath.Join(dir, name)); got != perm {
			t.Errorf("unrelated %s: %04o, want it kept at %04o", name, got, perm)
		}
	}
	for path, want := range map[string]os.FileMode{dir: 0o755, filepath.Join(dir, "sub"): 0o755,
		filepath.Join(dir, "sub", "deep.json"): 0o644, outside: 0o644} {
		if got := mode(t, path); got != want {
			t.Errorf("%s: %04o, want it kept at %04o", path, got, want)
		}
	}
	if again, err := AuthFiles(dir); err != nil || again != 0 {
		t.Fatalf("second pass: %d, %v", again, err)
	}
	if missing, err := AuthFiles(filepath.Join(dir, "missing")); err != nil || missing != 0 {
		t.Fatalf("missing dir: %d, %v", missing, err)
	}
}

func TestFileAndOpenFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file modes")
	}
	path := filepath.Join(t.TempDir(), "c.yaml")
	write(t, path, 0o644)
	found, changed, err := File(path)
	if err != nil || !changed || found != 0o644 || mode(t, path) != 0o600 {
		t.Fatalf("File: %04o %v %v, now %04o", found, changed, err, mode(t, path))
	}
	if err = os.Chmod(path, 0o640); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(path, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = f.Close() }()
	found, changed, err = OpenFile(f)
	if err != nil || !changed || found != 0o640 || mode(t, path) != 0o600 {
		t.Fatalf("OpenFile: %04o %v %v, now %04o", found, changed, err, mode(t, path))
	}
}

// A mode change the system refuses (a file owned by another user) is reported, never taken as done.
func TestFileReportsARefusedChange(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file modes")
	}
	path := filepath.Join(t.TempDir(), "c.yaml")
	write(t, path, 0o644)
	defer SetChmodErrorForTests(&fs.PathError{Op: "chmod", Path: path, Err: fs.ErrPermission})()
	found, changed, err := File(path)
	if !errors.Is(err, fs.ErrPermission) || changed || found != 0o644 || mode(t, path) != 0o644 {
		t.Fatalf("File: %04o %v %v", found, changed, err)
	}
	dir := t.TempDir()
	write(t, filepath.Join(dir, "a.json"), 0o644)
	if n, err := AuthFiles(dir); n != 0 || !errors.Is(err, fs.ErrPermission) {
		t.Fatalf("AuthFiles: %d, %v", n, err)
	}
}
