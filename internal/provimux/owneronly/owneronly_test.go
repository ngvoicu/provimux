package owneronly

import (
	"errors"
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

func TestDirTightensDirectoryAndItsEntries(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file modes")
	}
	dir := filepath.Join(t.TempDir(), "auths")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(dir, "claude-a.json"), []byte("{}"), 0o600))
	must(os.WriteFile(filepath.Join(dir, "codex-b.json"), []byte("{}"), 0o600))
	must(os.WriteFile(filepath.Join(dir, "already.json"), []byte("{}"), 0o600))
	must(os.Mkdir(filepath.Join(dir, "model-lists"), 0o700))
	outside := filepath.Join(t.TempDir(), "outside.txt")
	must(os.WriteFile(outside, []byte("x"), 0o600))
	must(os.Chmod(outside, 0o644))
	must(os.Symlink(outside, filepath.Join(dir, "link")))
	must(os.Chmod(dir, 0o755))
	must(os.Chmod(filepath.Join(dir, "claude-a.json"), 0o644))
	must(os.Chmod(filepath.Join(dir, "codex-b.json"), 0o664))
	must(os.Chmod(filepath.Join(dir, "model-lists"), 0o755))

	result, err := Dir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !result.Dir || result.DirFound != 0o755 || result.Files != 2 || result.Subdirs != 1 {
		t.Fatalf("result %+v", result)
	}
	for path, want := range map[string]os.FileMode{
		dir: 0o700, filepath.Join(dir, "claude-a.json"): 0o600, filepath.Join(dir, "codex-b.json"): 0o600,
		filepath.Join(dir, "already.json"): 0o600, filepath.Join(dir, "model-lists"): 0o700,
		outside: 0o644, // a symlink's target is not ours to change
	} {
		if got := mode(t, path); got != want {
			t.Errorf("%s: %04o, want %04o", path, got, want)
		}
	}
	again, err := Dir(dir)
	if err != nil || again.Changed() {
		t.Fatalf("second pass: %+v, %v", again, err)
	}
	if missing, err := Dir(filepath.Join(dir, "missing")); err != nil || missing.Changed() {
		t.Fatalf("missing dir: %+v, %v", missing, err)
	}
}

func TestDirRefusesHomeAndRoot(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file modes")
	}
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, dir := range []string{"/", home, filepath.Dir(home)} {
		if _, err := Dir(dir); !errors.Is(err, ErrNotOwnDir) {
			t.Errorf("%s: err %v, want ErrNotOwnDir", dir, err)
		}
	}
	inside := filepath.Join(home, ".cli-proxy-api")
	if err := os.Mkdir(inside, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Dir(inside); err != nil {
		t.Fatalf("a directory inside home: %v", err)
	}
	if got := mode(t, inside); got != 0o700 {
		t.Fatalf("inside home: %04o", got)
	}
}

func TestFileAndOpenFile(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Unix file modes")
	}
	path := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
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
