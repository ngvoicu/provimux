package cliproxy

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io/fs"
	"time"

	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	log "github.com/sirupsen/logrus"
)

// provimuxAffinityAccountIdentities: auth ID -> stable vendor identity ("" when it has none).
func (s *Service) provimuxAffinityAccountIdentities() map[string]string {
	out := map[string]string{}
	if s.coreManager == nil {
		return out
	}
	for _, auth := range s.coreManager.List() {
		identity, _ := coreauth.ProvimuxAccountIdentity(auth)
		out[auth.ID] = identity
	}
	return out
}

// observe records what each auth ID is now. An auth ID first seen after the start is watched from
// now; one whose identity differs from before, or that is missing, is tainted for the rest of the
// run: none of its bindings is written again. Called under writeMu, every few seconds and twice
// around each capture.
func (rt *provimuxAffinityRuntime) observe(identities map[string]string, now time.Time, atStart bool) {
	for authID, identity := range identities {
		sum := ""
		if identity != "" {
			digest := sha256.Sum256([]byte(identity))
			sum = hex.EncodeToString(digest[:])
		}
		previous, seen := rt.identities[authID]
		switch {
		case !seen:
			since := now
			if atStart {
				since = time.Time{}
			}
			rt.identities[authID] = provimuxAffinityIdentity{identity: sum, since: since}
		case previous.identity != sum:
			// Any change, an identity appearing where there was none included: the login file may now
			// be another account's (a login without ids replaced by one with them, or by one that gets
			// them at its first request), so it is left out for the rest of the run. Upstream saves the
			// ids it fills to the login file: such a login is kept from the next start.
			previous.identity, previous.tainted = sum, true
			rt.identities[authID] = previous
		}
	}
	for authID, previous := range rt.identities {
		if _, present := identities[authID]; !present && !previous.tainted {
			previous.tainted = true
			rt.identities[authID] = previous
		}
	}
}
func (s *Service) provimuxAffinityLoop(ctx context.Context, rt *provimuxAffinityRuntime, stop, done chan struct{}) {
	defer close(done)
	check := provimuxAffinityCheck
	if interval := provimuxAffinitySnapshotInterval(); interval < check {
		check = interval
	}
	ticker := time.NewTicker(check)
	defer ticker.Stop()
	last := time.Now()
	for {
		select {
		case <-ctx.Done():
			return
		case <-stop:
			return
		case <-ticker.C:
		}
		due := time.Since(last) >= provimuxAffinitySnapshotInterval()
		if due {
			last = time.Now()
		}
		s.provimuxAffinityTick(rt, due)
	}
}

// provimuxAffinityTick applies the configuration now and, when due and allowed, writes.
func (s *Service) provimuxAffinityTick(rt *provimuxAffinityRuntime, write bool) {
	rt.writeMu.Lock()
	defer rt.writeMu.Unlock()
	cfg := s.currentConfig()
	rt.observe(s.provimuxAffinityAccountIdentities(), time.Now(), false)
	if snapshot, secret, ok := s.provimuxAffinityApply(rt, cfg, false); ok && write {
		_, key, _ := provimuxAffinityPaths(cfg)
		s.provimuxAffinityWriteLocked(rt, snapshot, key, secret)
	}
	rt.settleWarning()
}

// provimuxAffinityStop ends the loop and writes the bindings once more (or removes our files when
// the feature is off). Called by Shutdown when the process is told to stop, before upstream's
// StopAutoRefresh. On a stalled disk it gives up after provimuxAffinityStopDeadline: the write
// is cancelled (it never lands), the last one written stays, and the store's lock is released
// when that write returns (or the process ends).
func (s *Service) provimuxAffinityStop() {
	if s == nil {
		return
	}
	value, ok := provimuxAffinityRuntimes.Load(s)
	if !ok {
		return
	}
	rt := value.(*provimuxAffinityRuntime)
	deadline := time.NewTimer(provimuxAffinityStopDeadline)
	defer deadline.Stop()
	rt.statusMu.Lock()
	stop, done := rt.stop, rt.done
	rt.stop, rt.done = nil, nil
	rt.statusMu.Unlock()
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		if stop != nil {
			close(stop)
			<-done
		}
		s.provimuxAffinityTick(rt, true)
		rt.cancelled.Store(true)
		rt.writeMu.Lock()
		rt.releaseLock()
		rt.writeMu.Unlock()
	}()
	select {
	case <-finished:
	case <-deadline.C:
		rt.cancelled.Store(true)
		log.Warnf("session affinity: the snapshot at stop did not finish within %s; it is given up and the last one written stays", provimuxAffinityStopDeadline)
	}
	provimuxAffinityRuntimes.Delete(s)
}

// provimuxAffinityWriteLocked writes the bindings in memory now, under writeMu. The identities
// are read before and after the copy; a binding is written only for an account whose identity
// was the same at every check from the binding's last use to this write. The copy is taken under
// the session cache's read lock; encryption and the write happen after it is released.
func (s *Service) provimuxAffinityWriteLocked(rt *provimuxAffinityRuntime, snapshot, key string, secret []byte) {
	leftOut, noIdentity := 0, 0
	errWrite := func() error {
		if secret == nil {
			made, errMake := provimuxAffinityMakeKey(key)
			if errMake != nil {
				if errors.Is(errMake, fs.ErrExist) {
					return &provimuxAffinityBlocked{provimuxReasonInUse, key + " appeared while writing; the next check reads it"}
				}
				return errMake
			}
			secret = made
		}
		if errLock := rt.takeLock(key); errLock != nil {
			return errLock
		}
		before := s.provimuxAffinityAccountIdentities()
		rt.observe(before, time.Now(), false)
		now := time.Now()
		owner := map[string]string{} // token -> auth ID
		state, errCapture := coreauth.ProvimuxAffinityCapture(s.coreManager.Selector(), func(authID string, lastUse time.Time) (string, bool) {
			identity, present := before[authID]
			seen, watched := rt.identities[authID]
			if present && identity == "" {
				// An account the gateway cannot name as its vendor does: nothing to find it by after a
				// restart.
				noIdentity++
				return "", false
			}
			if !present {
				leftOut++
				return "", false
			}
			if !watched || seen.tainted || lastUse.Before(seen.since) {
				leftOut++
				return "", false
			}
			token := provimuxAffinityAccount(secret, identity)
			owner[token] = authID
			return token, true
		}, now)
		if errCapture != nil {
			return errCapture
		}
		rt.observe(s.provimuxAffinityAccountIdentities(), time.Now(), false)
		kept := state.Sessions[:0]
		for _, session := range state.Sessions {
			if rt.identities[owner[session.Account]].tainted {
				leftOut++
				continue
			}
			kept = append(kept, session)
		}
		state.Sessions = kept
		for i := range state.Sessions {
			if scope := state.Sessions[i].Scope; scope != "" {
				state.Sessions[i].Scope = provimuxAffinityScopeToken(secret, scope) // never the scope's hash itself
			}
		}
		sealed, errSeal := provimuxAffinitySeal(secret, state)
		if errSeal != nil {
			return errSeal
		}
		if errStore := provimuxAffinityWrite(snapshot, sealed, rt.publish(snapshot, secret)); errStore != nil {
			return errStore
		}
		written := now
		rt.update(func(status *ProvimuxAffinityPersistStatus) {
			status.LastWrittenAt, status.LastBindings, status.LeftOut, status.LeftOutNoIdentity = &written, len(state.Sessions), leftOut, noIdentity
		})
		return nil
	}()
	if errWrite != nil {
		if errors.Is(errWrite, errProvimuxAffinityCancelled) {
			log.Warnf("session affinity: %v", errWrite)
			return
		}
		if errors.Is(errWrite, fs.ErrPermission) {
			errWrite = &provimuxAffinityBlocked{provimuxReasonNotWritable, provimuxAffinityStableError(errWrite)}
		}
		if rt.block(errWrite) {
			return
		}
		rt.update(func(status *ProvimuxAffinityPersistStatus) { status.LastError = errWrite.Error() })
		log.Warnf("session affinity: bindings not written: %v", errWrite)
		return
	}
	rt.update(func(status *ProvimuxAffinityPersistStatus) { status.LastError = "" })
}
