// Package owneronly keeps Provimux's secrets readable by their owner alone: the config file (provider keys,
// client keys, the management key) at 0600, and the auth directory (logins, tokens, state) at 0700 with its files
// at 0600. On Windows, where these modes mean nothing, every function does nothing.
package owneronly

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
)

// FileMode and DirMode are the modes an owner-only file and directory get.
const (
	FileMode fs.FileMode = 0o600
	DirMode  fs.FileMode = 0o700
)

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
	if err = os.Chmod(path, FileMode); err != nil {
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
	if err = file.Chmod(FileMode); err != nil {
		return found, false, err
	}
	return found, true, nil
}

// DirResult is what Dir changed.
type DirResult struct {
	DirFound fs.FileMode // the directory's mode before
	Dir      bool        // the directory was set to 0700
	Files    int         // regular files set to 0600
	Subdirs  int         // directories inside set to 0700
}

// Changed reports whether Dir changed anything.
func (r DirResult) Changed() bool { return r.Dir || r.Files > 0 || r.Subdirs > 0 }

// ErrNotOwnDir is returned by Dir for a directory it will not tighten: the filesystem root, the home directory,
// or one of its ancestors (an auth-dir set to "~" by mistake must not make every file there 0600).
var ErrNotOwnDir = errors.New("not tightened: the directory is the root, the home directory or above it")

// Dir sets dir to 0700, and its direct entries to 0700 (directories) or 0600 (regular files) when group or
// others have any permission on them. Symlinks and anything deeper are left as they are: with dir at 0700 nobody
// else reaches them. A missing dir is no error.
func Dir(dir string) (result DirResult, err error) {
	if !supported() || dir == "" {
		return result, nil
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return result, err
	}
	if tooWide(abs) {
		return result, ErrNotOwnDir
	}
	info, err := os.Stat(abs)
	if errors.Is(err, fs.ErrNotExist) {
		return result, nil
	}
	if err != nil {
		return result, err
	}
	if !info.IsDir() {
		return result, nil
	}
	result.DirFound = info.Mode().Perm()
	if result.DirFound&0o077 != 0 {
		if err = os.Chmod(abs, DirMode); err != nil {
			return result, err
		}
		result.Dir = true
	}
	entries, err := os.ReadDir(abs)
	if err != nil {
		return result, err
	}
	var errs []error
	for _, entry := range entries {
		if entry.Type()&fs.ModeSymlink != 0 {
			continue
		}
		entryInfo, errInfo := entry.Info()
		if errInfo != nil {
			if !errors.Is(errInfo, fs.ErrNotExist) {
				errs = append(errs, errInfo)
			}
			continue
		}
		perm := entryInfo.Mode().Perm()
		if perm&0o077 == 0 {
			continue
		}
		path := filepath.Join(abs, entry.Name())
		switch {
		case entryInfo.IsDir():
			if errChmod := os.Chmod(path, DirMode); errChmod != nil {
				errs = append(errs, errChmod)
				continue
			}
			result.Subdirs++
		case entryInfo.Mode().IsRegular():
			if errChmod := os.Chmod(path, FileMode); errChmod != nil {
				errs = append(errs, errChmod)
				continue
			}
			result.Files++
		}
	}
	return result, errors.Join(errs...)
}

// tooWide reports whether abs is the filesystem root, the home directory, or an ancestor of it.
func tooWide(abs string) bool {
	abs = filepath.Clean(abs)
	if abs == filepath.Dir(abs) {
		return true
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return false
	}
	home = filepath.Clean(home)
	if resolved, errEval := filepath.EvalSymlinks(home); errEval == nil {
		if real, errReal := filepath.EvalSymlinks(abs); errReal == nil && (real == resolved || isAncestor(real, resolved)) {
			return true
		}
	}
	return abs == home || isAncestor(abs, home)
}

func isAncestor(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && rel != "." && rel != ".." && !filepath.IsAbs(rel) && !startsWithDotDot(rel)
}

func startsWithDotDot(rel string) bool {
	return rel == ".." || len(rel) > 2 && rel[:3] == ".."+string(filepath.Separator)
}
