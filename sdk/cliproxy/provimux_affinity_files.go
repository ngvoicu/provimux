package cliproxy

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// provimuxAffinityBlocked is a reason not to touch the files, with its detail.
type provimuxAffinityBlocked struct{ reason, detail string }

func (b *provimuxAffinityBlocked) Error() string { return b.reason + ": " + b.detail }

func provimuxAffinityNotOurs(path, what string) error {
	return &provimuxAffinityBlocked{provimuxReasonForeignFile, fmt.Sprintf(
		"%s is not a Provimux session-affinity %s that authenticates (another program's file, or a damaged one): it is left as it is; remove it by hand", path, what)}
}

// checkSnapshot: the snapshot is absent, or authenticates under secret. A file already
// authenticated and unchanged since is not read again.
func (rt *provimuxAffinityRuntime) checkSnapshot(snapshot string, secret []byte) error {
	if info, errStat := os.Lstat(snapshot); errStat == nil && rt.verified != nil && os.SameFile(info, rt.verified) &&
		info.Size() == rt.verified.Size() && info.ModTime().Equal(rt.verified.ModTime()) {
		return nil
	}
	present, ours, info := provimuxAffinityAuthenticates(snapshot, secret)
	if !present {
		rt.verified = nil
		return nil
	}
	if !ours {
		rt.verified = nil
		return provimuxAffinityNotOurs(snapshot, "snapshot")
	}
	rt.verified = info
	return nil
}

// takeLock holds the store's lock (on the key file) for this service, or says who holds it.
func (rt *provimuxAffinityRuntime) takeLock(key string) error {
	if rt.lock != nil && rt.lockPath == key {
		return nil
	}
	// The lock belongs to the path: a store that moved lets the old one go first.
	rt.releaseLock()
	file, errOpen := os.OpenFile(key, os.O_RDONLY, 0)
	if errOpen != nil {
		return &provimuxAffinityBlocked{provimuxReasonPathUnusable, errOpen.Error()}
	}
	if errLock := provimuxAffinityLockFile(file); errLock != nil {
		_ = file.Close()
		if errors.Is(errLock, errProvimuxAffinityLocked) {
			return &provimuxAffinityBlocked{provimuxReasonInUse, key + " is locked by another Provimux writing this store; this one writes when it is released"}
		}
		return &provimuxAffinityBlocked{provimuxReasonPathUnusable, errLock.Error()}
	}
	rt.lock, rt.lockPath = file, key
	return nil
}

// releaseLock lets the store's lock go (closing the file releases it).
func (rt *provimuxAffinityRuntime) releaseLock() {
	if rt.lock != nil {
		_ = rt.lock.Close()
		rt.lock, rt.lockPath = nil, ""
	}
}

// provimuxAffinityWrite writes data to a temporary file of ours beside path (write, sync, close)
// and hands it to publish, which renames it over path or removes it. A variable so a test can make
// the disk full or slow.
var provimuxAffinityWrite = func(path string, data []byte, publish func(tmp string) error) error {
	if hook := provimuxAffinityBeforeWrite.Load(); hook != nil {
		(*hook)()
	}
	tmp, errCreate := os.CreateTemp(filepath.Dir(path), "."+filepath.Base(path)+".tmp-*")
	if errCreate != nil {
		return errCreate
	}
	name := tmp.Name()
	fail := func(err error) error {
		_ = tmp.Close()
		_ = os.Remove(name)
		return err
	}
	if errChmod := tmp.Chmod(0o600); errChmod != nil {
		return fail(errChmod)
	}
	if _, errWrite := tmp.Write(data); errWrite != nil {
		return fail(errWrite)
	}
	if errSync := tmp.Sync(); errSync != nil {
		return fail(errSync)
	}
	if errClose := tmp.Close(); errClose != nil {
		_ = os.Remove(name)
		return errClose
	}
	return publish(name)
}

var errProvimuxAffinityCancelled = errors.New("the write was given up (the service stopped, or another holds the store)")

// publish renames tmp over snapshot, only when this writer still holds the lock, was not cancelled,
// and what is at snapshot is absent or authenticates under secret. Otherwise it removes tmp.
func (rt *provimuxAffinityRuntime) publish(snapshot string, secret []byte) func(tmp string) error {
	return func(tmp string) error {
		if rt.cancelled.Load() || rt.lock == nil {
			_ = os.Remove(tmp)
			return errProvimuxAffinityCancelled
		}
		rt.verified = nil
		if errOurs := rt.checkSnapshot(snapshot, secret); errOurs != nil {
			_ = os.Remove(tmp)
			return errOurs
		}
		if errRename := os.Rename(tmp, snapshot); errRename != nil {
			_ = os.Remove(tmp)
			return errRename
		}
		if d, errOpen := os.Open(filepath.Dir(snapshot)); errOpen == nil {
			_ = d.Sync()
			_ = d.Close()
		}
		rt.verified = nil
		return nil
	}
}

// provimuxAffinityStableError is err's text without the random part of a probe's or temporary file's name
// (".kv.db.affinity.probe-123" is written ".kv.db.affinity.probe-*"), so the same cause reads the same at every
// check, and a blocked state is logged once.
func provimuxAffinityStableError(err error) string {
	var pathErr *fs.PathError
	if !errors.As(err, &pathErr) {
		return err.Error()
	}
	name := filepath.Base(pathErr.Path)
	for _, marker := range []string{".probe-", ".tmp-"} {
		if at := strings.LastIndex(name, marker); at >= 0 {
			name = name[:at+len(marker)] + "*"
			return (&fs.PathError{Op: pathErr.Op, Path: filepath.Join(filepath.Dir(pathErr.Path), name), Err: pathErr.Err}).Error()
		}
	}
	return err.Error()
}

// provimuxAffinityWritable checks that the directory takes a file of ours and lets it go again.
func provimuxAffinityWritable(snapshot string) error {
	probe, errCreate := os.CreateTemp(filepath.Dir(snapshot), "."+filepath.Base(snapshot)+".probe-*")
	if errCreate != nil {
		return errCreate
	}
	name := probe.Name()
	_ = probe.Close()
	return os.Remove(name)
}

// removeOurs removes our files: the snapshot and our temporary files when they authenticate under
// our key, then the key. Nothing is removed without our key, or while another holds the store.
func (rt *provimuxAffinityRuntime) removeOurs(snapshot, key string) error {
	secret, _, errKey := provimuxAffinityReadKey(key)
	if errKey != nil {
		return errKey
	}
	if secret == nil {
		return nil
	}
	if errLock := rt.takeLock(key); errLock != nil {
		return errLock
	}
	defer rt.releaseLock()
	var errs []error
	if present, ours, _ := provimuxAffinityAuthenticates(snapshot, secret); present && ours {
		if errRemove := os.Remove(snapshot); errRemove != nil && !errors.Is(errRemove, fs.ErrNotExist) {
			errs = append(errs, errRemove)
		}
	} else if present {
		errs = append(errs, provimuxAffinityNotOurs(snapshot, "snapshot"))
	}
	rt.verified = nil
	provimuxAffinityRemoveTemps(snapshot, secret)
	rt.releaseLock()
	if errRemove := os.Remove(key); errRemove != nil && !errors.Is(errRemove, fs.ErrNotExist) {
		errs = append(errs, errRemove)
	}
	return errors.Join(errs...)
}

// provimuxAffinityRemoveTemps removes the temporary files of ours beside snapshot (found by name in
// its own directory, removed only when they authenticate under secret): what a process that ended
// in the middle of a write left. The caller holds the store's lock, so no live writer owns them.
func provimuxAffinityRemoveTemps(snapshot string, secret []byte) {
	prefix := "." + filepath.Base(snapshot) + ".tmp-"
	entries, errDir := os.ReadDir(filepath.Dir(snapshot))
	if errDir != nil {
		return
	}
	for _, entry := range entries {
		if !strings.HasPrefix(entry.Name(), prefix) {
			continue
		}
		leftover := filepath.Join(filepath.Dir(snapshot), entry.Name())
		if _, ours, _ := provimuxAffinityAuthenticates(leftover, secret); ours {
			_ = os.Remove(leftover)
		}
	}
}
