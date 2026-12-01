// Package owneronly keeps Provimux's secrets readable by their owner alone: the config file (provider keys,
// client keys, the management key) at 0600, and the files Provimux itself writes in the auth folder (login
// credentials and its state) at 0600. Nothing else is ever changed. On Windows, where these modes mean nothing,
// every function does nothing.
package owneronly

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// FileMode is the mode an owner-only file gets; DirMode the mode a new auth folder is created with.
const (
	FileMode fs.FileMode = 0o600
	DirMode  fs.FileMode = 0o700
)

// chmod and fchmod change a mode; tests replace them to see a change refused.
var (
	chmod  = os.Chmod
	fchmod = func(f *os.File, mode fs.FileMode) error { return f.Chmod(mode) }
)

// SetChmodErrorForTests makes every mode change fail with err until the returned function is called.
func SetChmodErrorForTests(err error) (restore func()) {
	oldChmod, oldFchmod := chmod, fchmod
	chmod = func(string, fs.FileMode) error { return err }
	fchmod = func(*os.File, fs.FileMode) error { return err }
	return func() { chmod, fchmod = oldChmod, oldFchmod }
}

func supported() bool { return runtime.GOOS != "windows" }

// File sets the regular file at path to 0600 when its group or others have any permission. It follows a symlink
// (the config may be one). A missing file is no error. It returns the mode found and whether it changed it.
func File(path string) (found fs.FileMode, changed bool, err error) {
	if !supported() || path == "" {
		return 0, false, nil
	}
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, false, nil
	}
	if err != nil {
		return 0, false, err
	}
	found = info.Mode().Perm()
	if !info.Mode().IsRegular() || found&0o077 == 0 {
		return found, false, nil
	}
	if err = chmod(path, FileMode); err != nil {
		return found, false, err
	}
	return found, true, nil
}

// OpenFile is File for a file already open (a config being written): fchmod, so the mode changes on exactly the
// file written.
func OpenFile(file *os.File) (found fs.FileMode, changed bool, err error) {
	if !supported() || file == nil {
		return 0, false, nil
	}
	info, err := file.Stat()
	if err != nil {
		return 0, false, err
	}
	found = info.Mode().Perm()
	if !info.Mode().IsRegular() || found&0o077 == 0 {
		return found, false, nil
	}
	if err = fchmod(file, FileMode); err != nil {
		return found, false, err
	}
	return found, true, nil
}

// IsAuthFile reports whether name (a file directly in the auth folder) is one Provimux writes: a login
// credential (*.json, which is what the auth folder loads as a login), the key-value store (kv.db) with its
// affinity files (kv.db.affinity, kv.db.affinity-key), and the answered-by record (provimux-answered.v1).
func IsAuthFile(name string) bool {
	switch name {
	case "kv.db", "kv.db.affinity", "kv.db.affinity-key", "provimux-answered.v1":
		return true
	}
	return strings.HasSuffix(strings.ToLower(name), ".json")
}

// AuthFiles sets the files Provimux writes directly in dir (IsAuthFile) to 0600 when group or others have any
// permission on them. Every other entry, the directory itself, symlinks and anything deeper keep their modes. A
// missing dir is no error. It returns how many files it changed.
func AuthFiles(dir string) (changed int, err error) {
	if !supported() || dir == "" {
		return 0, nil
	}
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	var errs []error
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !IsAuthFile(entry.Name()) {
			continue
		}
		_, done, errFile := File(filepath.Join(dir, entry.Name()))
		if errFile != nil && !errors.Is(errFile, fs.ErrNotExist) {
			errs = append(errs, errFile)
		}
		if done {
			changed++
		}
	}
	return changed, errors.Join(errs...)
}
