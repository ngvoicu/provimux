package cliproxy

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"sync"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/api/handlers/management"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	cliproxysession "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	log "github.com/sirupsen/logrus"
)

// provimuxAffinityScopesBack turns each session's scope token back into the caller scope of a client
// key configured now, and leaves out the sessions of any other: a key removed since, or a scope no
// configured key makes (another access provider's). It returns how many it left out.
func (s *Service) provimuxAffinityScopesBack(state *coreauth.ProvimuxAffinityState, secret []byte) int {
	if state == nil {
		return 0
	}
	scopes := map[string]string{} // token -> scope
	if cfg := s.currentConfig(); cfg != nil {
		for _, key := range cfg.APIKeys {
			if scope := cliproxysession.CallerScope(key); scope != "" {
				scopes[provimuxAffinityScopeToken(secret, scope)] = scope
			}
		}
	}
	left := 0
	kept := state.Sessions[:0]
	for _, session := range state.Sessions {
		if session.Scope != "" {
			scope, known := scopes[session.Scope]
			if !known {
				left++
				continue
			}
			session.Scope = scope
		}
		kept = append(kept, session)
	}
	state.Sessions = kept
	return left
}

// provimuxAffinityStart puts the last run's bindings back (once), then watches the setting and
// writes the bindings every few minutes. Called by Run before the server is created.
func (s *Service) provimuxAffinityStart(ctx context.Context) {
	if s == nil || s.coreManager == nil {
		return
	}
	rt := s.provimuxAffinityRuntime()
	management.SetProvimuxAffinityPersistSource(func() any { return rt.currentStatus() })
	cfg := s.currentConfig()
	now := time.Now()
	// The disk work of the start (the checks, the read, the removal of what a write cut short left)
	// gets a deadline like the stop's write: on a disk that does not answer, the gateway starts
	// without restoring, and a read that returns later is not used.
	var (
		startMu    sync.Mutex
		abandoned  bool // the start went on without this read
		restoredIn bool // the bindings were put back before the deadline
	)
	finished := make(chan struct{})
	go func() {
		defer close(finished)
		rt.writeMu.Lock()
		defer rt.writeMu.Unlock()
		if hook := provimuxAffinityBeforeRead.Load(); hook != nil {
			(*hook)()
		}
		rt.observe(s.provimuxAffinityAccountIdentities(), now, true)
		snapshot, secret, ok := s.provimuxAffinityApply(rt, cfg, true)
		if !ok {
			startMu.Lock()
			defer startMu.Unlock()
			if !abandoned {
				restoredIn = true
				rt.update(func(status *ProvimuxAffinityPersistStatus) {
					status.StartNote = "nothing restored: " + status.Reason
				})
			}
			rt.settleWarning()
			return
		}
		if secret != nil && rt.lock != nil {
			provimuxAffinityRemoveTemps(snapshot, secret)
		}
		state, note := s.provimuxAffinityReadSnapshot(snapshot, secret)
		startMu.Lock()
		defer startMu.Unlock()
		if abandoned {
			return
		}
		restoredIn = true
		var restored *coreauth.ProvimuxAffinityRestored
		if state != nil {
			restored, note = s.provimuxAffinityRestore(state, secret, now)
		}
		rt.update(func(status *ProvimuxAffinityPersistStatus) {
			status.RestoredAtStart, status.StartNote = restored, note
		})
		rt.settleWarning()
	}()
	deadline := time.NewTimer(provimuxAffinityStartDeadline)
	select {
	case <-finished:
	case <-deadline.C:
		startMu.Lock()
		if restoredIn {
			startMu.Unlock()
			<-finished
			break
		}
		abandoned = true
		startMu.Unlock()
		note := fmt.Sprintf("nothing restored: the disk did not answer within %s", provimuxAffinityStartDeadline)
		rt.update(func(status *ProvimuxAffinityPersistStatus) { status.StartNote = note })
		log.Warnf("session affinity: %s; the gateway starts without the last run's bindings", note)
	}
	deadline.Stop()

	stop, done := make(chan struct{}), make(chan struct{})
	rt.statusMu.Lock()
	rt.stop, rt.done = stop, done
	rt.statusMu.Unlock()
	go s.provimuxAffinityLoop(ctx, rt, stop, done)
}

// provimuxAffinityReadSnapshot reads the snapshot (authenticated by provimuxAffinityApply): nil and
// why when there is nothing to restore. The snapshot stays: the next write replaces it.
func (s *Service) provimuxAffinityReadSnapshot(snapshot string, secret []byte) (*coreauth.ProvimuxAffinityState, string) {
	data, errRead := os.ReadFile(snapshot)
	if errRead != nil {
		if errors.Is(errRead, fs.ErrNotExist) {
			return nil, "no snapshot"
		}
		return nil, errRead.Error()
	}
	state, errOpen := provimuxAffinityOpen(secret, data)
	if errOpen != nil {
		log.Warnf("session affinity: last run's bindings not restored: %v", errOpen)
		return nil, errOpen.Error()
	}
	return state, ""
}

// provimuxAffinityRestore puts the bindings of a snapshot back, each to the auth whose identity it
// names now. Memory only: the disk was read before.
func (s *Service) provimuxAffinityRestore(state *coreauth.ProvimuxAffinityState, secret []byte, now time.Time) (*coreauth.ProvimuxAffinityRestored, string) {
	accounts := make(map[string]string)
	ambiguous := make(map[string]bool)
	for authID, identity := range s.provimuxAffinityAccountIdentities() {
		if identity == "" {
			continue
		}
		token := provimuxAffinityAccount(secret, identity)
		if previous, seen := accounts[token]; seen && previous != authID {
			ambiguous[token] = true
			continue
		}
		accounts[token] = authID
	}
	for token := range ambiguous {
		delete(accounts, token)
	}
	unknownScopes := s.provimuxAffinityScopesBack(state, secret)
	restored, errRestore := coreauth.ProvimuxAffinityRestore(s.coreManager.Selector(), state, accounts, now)
	restored.UnknownScopes = unknownScopes
	if errRestore != nil {
		log.Warnf("session affinity: last run's bindings not restored: %v", errRestore)
		return &restored, errRestore.Error()
	}
	log.Infof("session affinity: %d bindings of the last run restored (%d expired, %d for accounts no longer here, %d for client keys no longer here, %d of conversations this build names differently %v)", restored.Sessions, restored.Expired, restored.UnknownAccounts, restored.UnknownScopes, restored.OtherBuild, restored.OtherBuildKinds)
	return &restored, ""
}
