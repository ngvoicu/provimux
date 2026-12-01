package configaccess

import (
	"sync"
	"sync/atomic"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	log "github.com/sirupsen/logrus"
)

// Provimux: who may call the API when access.api-keys is empty.
//
// Upstream unregisters the config provider for an empty list, and the access manager lets every request through
// when no provider is registered: removing the last client key opened the gateway. Provimux keeps the provider
// with an empty key set, which refuses every request (401). Requests without a key are served only when
// access.allow-unauthenticated is on AND the listener the gateway really bound at start is a loopback address:
// the API server decides that once, at start (DecideAtStart, from internal/api), and a reload never changes it.
// Home mode keeps upstream's open access: Home clears the client keys itself, and the API server refuses to start
// a Home node off loopback unless home.allow-lan is set.

// RegisterFor is Register for a whole config: the same, except that a Home-mode config (whose client keys Home
// clears) keeps upstream's open access.
func RegisterFor(cfg *config.Config) {
	if cfg == nil {
		Register(nil)
		return
	}
	if cfg.Home.Enabled {
		register(&cfg.SDKConfig, true, false)
		return
	}
	Register(&cfg.SDKConfig)
}

// provimuxEmptyListOpen is true inside a test binary only: there an empty list keeps upstream's open access, so
// upstream's tests, which build configs without client keys and call the API without one, keep testing what they
// test (as server.restart-drain-seconds keeps upstream's default there). Provimux's own tests of the rule turn it
// off (SetEmptyListOpenForTests), and test/provimux/access_test.go checks the built gateway, where it is false.
var provimuxEmptyListOpen atomic.Bool

func init() { provimuxEmptyListOpen.Store(testing.Testing()) }

// SetEmptyListOpenForTests sets whether an empty client-key list is open in this process, and returns the previous
// value. For tests only.
func SetEmptyListOpenForTests(open bool) bool { return provimuxEmptyListOpen.Swap(open) }

// The decision made at start: whether this process serves requests without a key (decided), and whether it does.
var provimuxAnonymous struct {
	decided atomic.Bool
	allowed atomic.Bool
}

// DecideAtStart records, once the API listener is bound, whether requests without a client key are served for the
// rest of this process: allowed only when access.allow-unauthenticated is on and the bound address is loopback.
// Register it again (RegisterFor) after this call so the providers follow it.
func DecideAtStart(allowed bool) {
	provimuxAnonymous.allowed.Store(allowed)
	provimuxAnonymous.decided.Store(true)
}

// ResetDecisionForTests forgets the decision made at start. For tests only.
func ResetDecisionForTests() {
	provimuxAnonymous.decided.Store(false)
	provimuxAnonymous.allowed.Store(false)
	provimuxAccessLogged.Lock()
	provimuxAccessLogged.state = ""
	provimuxAccessLogged.Unlock()
}

// provimuxNoClientKeys reports whether the API is served without a client key: the list is empty and, for a normal
// config, the start decided so (wanted is the config's access.allow-unauthenticated, which only the start reads; a
// reload that changes it is logged as needing a restart). Home passes wanted=true and logState=false. An empty
// list otherwise registers the provider with no keys, which refuses every request.
func provimuxNoClientKeys(keys []string, wanted, logState bool) bool {
	allowed := provimuxAnonymous.allowed.Load()
	if !logState { // Home
		allowed = wanted
	}
	open := len(keys) == 0 && (allowed || provimuxEmptyListOpen.Load())
	if logState {
		state := "keys"
		switch {
		case open:
			state = "open"
		case len(keys) == 0:
			state = "refuse"
		}
		provimuxLogAccessState(state)
		if provimuxAnonymous.decided.Load() && wanted != allowed {
			provimuxLogNeedsRestart(wanted)
		}
	}
	return open
}

var provimuxAccessLogged struct {
	sync.Mutex
	state   string
	restart string
}

func provimuxLogAccessState(state string) {
	provimuxAccessLogged.Lock()
	defer provimuxAccessLogged.Unlock()
	if provimuxAccessLogged.state == state {
		return
	}
	provimuxAccessLogged.state = state
	switch state {
	case "refuse":
		log.Warn("access.api-keys is empty: every request to the API is refused (401). Add a client key under " +
			"access.api-keys (or in the console); a gateway listening on a loopback address only may set " +
			"access.allow-unauthenticated: true instead")
	case "open":
		log.Warn("access.allow-unauthenticated is on and access.api-keys is empty: the API answers requests " +
			"without a client key, on this machine only (the listener is a loopback address)")
	}
}

func provimuxLogNeedsRestart(wanted bool) {
	value := "false"
	if wanted {
		value = "true"
	}
	provimuxAccessLogged.Lock()
	defer provimuxAccessLogged.Unlock()
	if provimuxAccessLogged.restart == value {
		return
	}
	provimuxAccessLogged.restart = value
	log.Warnf("access.allow-unauthenticated is now %s in the config, but it is decided at start: the running "+
		"gateway keeps %t until it is restarted (needs a restart)", value, !wanted)
}
