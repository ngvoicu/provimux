package cliproxy

import (
	"errors"
	"path/filepath"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	log "github.com/sirupsen/logrus"
)

// provimuxAffinityApply evaluates the configuration and the files, under writeMu. When the
// feature is not in effect our files are removed. When it is, the files are checked: a key or a
// snapshot that does not authenticate, a key that is not private, or (with probe, or while it was
// the reason) a directory that cannot be written blocks it. ok: the snapshot may be read (secret is
// nil when there is no key yet). Taking the store's lock is tried too: held by another, the state
// says in-use and nothing is written, but the snapshot may still be read.
func (s *Service) provimuxAffinityApply(rt *provimuxAffinityRuntime, cfg *config.Config, probe bool) (snapshot string, secret []byte, ok bool) {
	setting, set, inEffect, reason := provimuxAffinityMode(cfg)
	snapshot, key, errPaths := provimuxAffinityPaths(cfg)
	previous := rt.currentStatus().Reason
	rt.update(func(status *ProvimuxAffinityPersistStatus) {
		status.Setting, status.Set, status.InEffect, status.Reason, status.Detail = setting, set, inEffect, reason, ""
		status.Snapshot, status.Key = snapshot, key
	})
	if rt.lock != nil && rt.lockPath != key {
		// The store moved: the old path's lock goes now, so another gateway of that store may write
		// it; this one touches the new path only once it holds the new path's lock.
		rt.releaseLock()
		rt.verified = nil
	}
	if errPaths != nil {
		rt.update(func(status *ProvimuxAffinityPersistStatus) {
			status.InEffect, status.Detail = false, errPaths.Error()
			if status.Reason == "" {
				status.Reason = provimuxReasonPathUnusable
			}
		})
		return snapshot, nil, false
	}
	if !inEffect {
		errRemove := rt.removeOurs(snapshot, key)
		rt.update(func(status *ProvimuxAffinityPersistStatus) {
			if errRemove != nil {
				status.LastError = "files of an earlier run not removed: " + errRemove.Error()
			} else {
				status.LastError = ""
			}
		})
		return snapshot, nil, false
	}
	if probe || previous == provimuxReasonNotWritable {
		if errWritable := provimuxAffinityWritable(snapshot); errWritable != nil {
			rt.block(&provimuxAffinityBlocked{provimuxReasonNotWritable, filepath.Dir(snapshot) + ": " + provimuxAffinityStableError(errWritable)})
			return snapshot, nil, false
		}
	}
	secret, keyNote, errKey := provimuxAffinityReadKey(key)
	if errKey != nil {
		rt.block(errKey)
		return snapshot, nil, false
	}
	if keyNote != "" {
		rt.update(func(status *ProvimuxAffinityPersistStatus) { status.KeyNote = keyNote })
	}
	if errOurs := rt.checkSnapshot(snapshot, secret); errOurs != nil {
		rt.block(errOurs)
		return snapshot, nil, false
	}
	if secret != nil {
		if errLock := rt.takeLock(key); errLock != nil {
			rt.block(errLock)
		}
	}
	return snapshot, secret, true
}

// block records a reason the files cannot be used.
func (rt *provimuxAffinityRuntime) block(err error) bool {
	var blocked *provimuxAffinityBlocked
	if !errors.As(err, &blocked) {
		return false
	}
	rt.update(func(status *ProvimuxAffinityPersistStatus) {
		status.InEffect, status.Reason, status.Detail = false, blocked.reason, blocked.detail
	})
	// Logged when the reason or its detail changes, not at every check. Under writeMu.
	if warning := blocked.Error(); warning != rt.warned {
		rt.warned = warning
		log.Warnf("session affinity: bindings not kept across restarts: %s", warning)
	}
	return true
}

// provimuxAffinityFileReasons are the reasons block records (the files, not the configuration).
var provimuxAffinityFileReasons = map[string]bool{provimuxReasonForeignFile: true, provimuxReasonKeyPrivate: true,
	provimuxReasonNotWritable: true, provimuxReasonPathUnusable: true, provimuxReasonInUse: true}

// settleWarning logs once that a blocked state logged before has cleared. Under writeMu, after a
// check.
func (rt *provimuxAffinityRuntime) settleWarning() {
	if rt.warned == "" {
		return
	}
	status := rt.currentStatus()
	if provimuxAffinityFileReasons[status.Reason] {
		return
	}
	now := "bindings are kept across restarts again"
	if !status.InEffect {
		now = "not in effect: " + status.Reason
	}
	log.Infof("session affinity: cleared (%s); %s", rt.warned, now)
	rt.warned = ""
}
