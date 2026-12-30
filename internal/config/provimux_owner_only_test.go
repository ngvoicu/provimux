package config

import (
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/owneronly"
	"github.com/sirupsen/logrus"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

func skipOwnerOnlyOnWindows(t *testing.T) {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("Unix file modes")
	}
}

func modeOf(t *testing.T, path string) os.FileMode {
	t.Helper()
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	return info.Mode().Perm()
}

// Provimux: at start, a config others can read is set to 0600, and the log says so; one already 0600 is left
// alone, without a line.
func TestProvimuxOwnerOnlyConfigAtStart(t *testing.T) {
	skipOwnerOnlyOnWindows(t)
	hook := logtest.NewGlobal()
	defer hook.Reset()
	path := filepath.Join(t.TempDir(), "provimux.conf")
	if err := os.WriteFile(path, []byte("config-version: 8\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, mode := range []os.FileMode{0o644, 0o640, 0o604, 0o666} {
		if err := os.Chmod(path, mode); err != nil {
			t.Fatal(err)
		}
		hook.Reset()
		ProvimuxOwnerOnlyConfigFile(path)
		if got := modeOf(t, path); got != 0o600 {
			t.Fatalf("from %04o: mode %04o, want 0600", mode, got)
		}
		entry := hook.LastEntry()
		if entry == nil || entry.Level != logrus.InfoLevel || !strings.Contains(entry.Message, "readable by other users") ||
			!strings.Contains(entry.Message, path) || !strings.Contains(entry.Message, "0600") {
			t.Fatalf("from %04o: log %+v, want the line that names the file and 0600", mode, entry)
		}
	}
	hook.Reset()
	ProvimuxOwnerOnlyConfigFile(path)
	if len(hook.AllEntries()) != 0 {
		t.Fatalf("an owner-only config logged %q", hook.LastEntry().Message)
	}
	if err := os.Chmod(path, 0o400); err != nil {
		t.Fatal(err)
	}
	ProvimuxOwnerOnlyConfigFile(path)
	if got := modeOf(t, path); got != 0o400 {
		t.Fatalf("an owner-only read-only config changed to %04o", got)
	}
	ProvimuxOwnerOnlyConfigFile(filepath.Join(t.TempDir(), "missing.yaml")) // no file: nothing to do, no panic
}

// Provimux: the start itself tightens the file (LoadConfig through the gateway's own sequence is covered end to
// end in test/provimux/access_test.go); every save leaves the file 0600, whatever it was.
func TestProvimuxOwnerOnlyConfigOnSave(t *testing.T) {
	skipOwnerOnlyOnWindows(t)
	path := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(path, []byte("config-version: 8\nserver:\n  port: 18501\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	snapshot, err := ReadConfigFileSnapshot(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = WriteConfigFileCAS(path, snapshot, []byte("config-version: 8\nserver:\n  port: 18502\n")); err != nil {
		t.Fatal(err)
	}
	if got := modeOf(t, path); got != 0o600 {
		t.Fatalf("after a save: mode %04o, want 0600", got)
	}

	created := filepath.Join(t.TempDir(), "new.yaml")
	if err = CreateConfigFile(created, []byte("config-version: 8\n")); err != nil {
		t.Fatal(err)
	}
	if got := modeOf(t, created); got != 0o600 {
		t.Fatalf("a created config: mode %04o, want 0600", got)
	}
}

// Provimux: a config whose mode cannot be changed (owned by another user) is not passed over in silence: an error
// names the file, says it stays readable by others, and gives the command its owner runs.
func TestProvimuxOwnerOnlyConfigRefusedChangeLogsError(t *testing.T) {
	skipOwnerOnlyOnWindows(t)
	hook := logtest.NewGlobal()
	defer hook.Reset()
	path := filepath.Join(t.TempDir(), "provimux.conf")
	if err := os.WriteFile(path, []byte("config-version: 8\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	defer owneronly.SetChmodErrorForTests(&fs.PathError{Op: "chmod", Path: path, Err: fs.ErrPermission})()
	ProvimuxOwnerOnlyConfigFile(path)
	entry := hook.LastEntry()
	if entry == nil || entry.Level != logrus.ErrorLevel {
		t.Fatalf("log %+v, want an error", entry)
	}
	for _, want := range []string{path, "readable by other users (mode 0644)", "could not be made", "chmod 600"} {
		if !strings.Contains(entry.Message, want) {
			t.Fatalf("error %q does not say %q", entry.Message, want)
		}
	}
	if got := modeOf(t, path); got != 0o644 {
		t.Fatalf("mode %04o", got)
	}
}
