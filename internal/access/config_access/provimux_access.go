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
// with an empty key set, which refuses every request (401), unless the config says
// access.allow-unauthenticated: true, which the config loader accepts only with a loopback server.host
// (internal/config/provimux_access.go). Home mode keeps upstream's behavior: Home clears the client keys itself
// and fronts its nodes.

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

// provimuxNoClientKeys reports whether the API is served without a client key: the list is empty and the config
// allows it. An empty list without the setting registers the provider with no keys, which refuses every request.
// With logState it logs the state once each time it changes.
func provimuxNoClientKeys(keys []string, allowUnauthenticated, logState bool) bool {
	open := len(keys) == 0 && (allowUnauthenticated || provimuxEmptyListOpen.Load())
	if logState {
		state := "keys"
		switch {
		case open:
			state = "open"
		case len(keys) == 0:
			state = "refuse"
		}
		provimuxLogAccessState(state)
	}
	return open
}

var provimuxAccessLogged struct {
	sync.Mutex
	state string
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
			"access.api-keys (or in the console); a gateway that only this machine reaches may set " +
			"access.allow-unauthenticated: true instead")
	case "open":
		log.Warn("access.allow-unauthenticated is on and access.api-keys is empty: the API answers requests " +
			"without a client key, on this machine only (server.host is a loopback address)")
	}
}
