package access

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	logtest "github.com/sirupsen/logrus/hooks/test"

	configaccess "github.com/router-for-me/CLIProxyAPI/v8/internal/access/config_access"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
)

// Provimux: who the access manager lets in, as the config changes the way a reload changes it. The rule of the
// built gateway, not the test binary's upstream default (configaccess.SetEmptyListOpenForTests).
func TestMain(m *testing.M) {
	configaccess.SetEmptyListOpenForTests(false)
	os.Exit(m.Run())
}

func accessConfig(t *testing.T, yaml string) *config.Config {
	t.Helper()
	cfg, err := config.ParseConfigBytes([]byte(yaml))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	return cfg
}

// letsIn reports whether the manager lets in a request carrying key ("" for none).
func letsIn(m *sdkaccess.Manager, key string) bool {
	r := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	if key != "" {
		r.Header.Set("Authorization", "Bearer "+key)
	}
	_, err := m.Authenticate(context.Background(), r)
	return err == nil
}

func TestProvimuxEmptyClientKeyListRefusesEveryRequest(t *testing.T) {
	m := sdkaccess.NewManager()
	cfg := accessConfig(t, "config-version: 8\naccess:\n  api-keys: []\n")
	if _, err := ApplyAccessProviders(m, nil, cfg); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"", "anything", "your-api-key-1"} {
		if letsIn(m, key) {
			t.Fatalf("empty list let in key %q", key)
		}
	}
	// Also with no access section at all, and with only blank entries.
	for _, yaml := range []string{"config-version: 8\n", "config-version: 8\naccess:\n  api-keys:\n    - \"\"\n    - \"  \"\n"} {
		if _, err := ApplyAccessProviders(m, nil, accessConfig(t, yaml)); err != nil {
			t.Fatal(err)
		}
		if letsIn(m, "") || letsIn(m, "x") {
			t.Fatalf("config %q let a request in", yaml)
		}
	}
}

// The README's promise: removing a key shuts out only that person, and removing the last key shuts out everyone.
func TestProvimuxRemovingKeysShutsOutOnlyThem(t *testing.T) {
	m := sdkaccess.NewManager()
	two := accessConfig(t, "config-version: 8\naccess:\n  api-keys: [\"key-of-ana-0001\", \"key-of-bo-00002\"]\n")
	if _, err := ApplyAccessProviders(m, nil, two); err != nil {
		t.Fatal(err)
	}
	if !letsIn(m, "key-of-ana-0001") || !letsIn(m, "key-of-bo-00002") || letsIn(m, "") || letsIn(m, "other") {
		t.Fatal("two keys: want exactly the two in")
	}
	one := accessConfig(t, "config-version: 8\naccess:\n  api-keys: [\"key-of-bo-00002\"]\n")
	if _, err := ApplyAccessProviders(m, two, one); err != nil {
		t.Fatal(err)
	}
	if letsIn(m, "key-of-ana-0001") || !letsIn(m, "key-of-bo-00002") || letsIn(m, "") {
		t.Fatal("after removing ana: want only bo in")
	}
	none := accessConfig(t, "config-version: 8\naccess:\n  api-keys: []\n")
	if _, err := ApplyAccessProviders(m, one, none); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"", "key-of-ana-0001", "key-of-bo-00002"} {
		if letsIn(m, key) {
			t.Fatalf("after removing the last key, %q is let in", key)
		}
	}
}

// The opt-in serves requests without a key only once the start decided so (the API server, on a loopback
// listener); with keys it changes nothing.
func TestProvimuxAllowUnauthenticatedDecidedAtStart(t *testing.T) {
	t.Cleanup(configaccess.ResetDecisionForTests)
	configaccess.ResetDecisionForTests()
	m := sdkaccess.NewManager()
	open := accessConfig(t, "config-version: 8\nserver:\n  host: \"127.0.0.1\"\naccess:\n  allow-unauthenticated: true\n  api-keys: []\n")
	if _, err := ApplyAccessProviders(m, nil, open); err != nil {
		t.Fatal(err)
	}
	if letsIn(m, "") {
		t.Fatal("before the start decided: want the empty list to refuse")
	}
	configaccess.DecideAtStart(true)
	if _, err := ApplyAccessProviders(m, nil, open); err != nil {
		t.Fatal(err)
	}
	if !letsIn(m, "") || !letsIn(m, "whatever") {
		t.Fatal("decided at start on loopback, no keys: want every request in")
	}
	keyed := accessConfig(t, "config-version: 8\nserver:\n  host: \"127.0.0.1\"\naccess:\n  allow-unauthenticated: true\n  api-keys: [\"key-of-ana-0001\"]\n")
	if _, err := ApplyAccessProviders(m, open, keyed); err != nil {
		t.Fatal(err)
	}
	if letsIn(m, "") || !letsIn(m, "key-of-ana-0001") {
		t.Fatal("with a key: want only the key in")
	}
}

// A reload never turns the opt-in on or off: the running value stays, and the log says it needs a restart.
func TestProvimuxAllowUnauthenticatedReloadNeedsRestart(t *testing.T) {
	t.Cleanup(configaccess.ResetDecisionForTests)
	hook := logtest.NewGlobal()
	defer hook.Reset()
	needsRestart := func() bool {
		for _, entry := range hook.AllEntries() {
			if strings.Contains(entry.Message, "needs a restart") {
				return true
			}
		}
		return false
	}
	closed := accessConfig(t, "config-version: 8\naccess:\n  api-keys: []\n")
	open := accessConfig(t, "config-version: 8\nserver:\n  host: \"127.0.0.1\"\naccess:\n  allow-unauthenticated: true\n  api-keys: []\n")

	// Started without it (any listener): a reload that turns it on changes nothing.
	configaccess.ResetDecisionForTests()
	configaccess.DecideAtStart(false)
	m := sdkaccess.NewManager()
	if _, err := ApplyAccessProviders(m, nil, closed); err != nil {
		t.Fatal(err)
	}
	hook.Reset()
	if _, err := ApplyAccessProviders(m, closed, open); err != nil {
		t.Fatal(err)
	}
	if letsIn(m, "") || !needsRestart() {
		t.Fatal("turned on by a reload: want still refused, and the needs-a-restart line")
	}

	// Started with it on loopback: a reload that turns it off keeps it on until the restart.
	configaccess.ResetDecisionForTests()
	configaccess.DecideAtStart(true)
	if _, err := ApplyAccessProviders(m, nil, open); err != nil {
		t.Fatal(err)
	}
	hook.Reset()
	if _, err := ApplyAccessProviders(m, open, closed); err != nil {
		t.Fatal(err)
	}
	if !letsIn(m, "") || !needsRestart() {
		t.Fatal("turned off by a reload: want the running value kept, and the needs-a-restart line")
	}
}

// Home mode keeps upstream's access: Home clears the client keys and fronts its nodes.
func TestProvimuxHomeModeKeepsUpstreamAccess(t *testing.T) {
	m := sdkaccess.NewManager()
	cfg := accessConfig(t, "config-version: 8\naccess:\n  api-keys: []\n")
	cfg.Home.Enabled = true
	if _, err := ApplyAccessProviders(m, nil, cfg); err != nil {
		t.Fatal(err)
	}
	if !letsIn(m, "") {
		t.Fatal("Home mode with no client keys: want upstream's open access")
	}
	cfg.Home.Enabled = false
	if _, err := ApplyAccessProviders(m, nil, cfg); err != nil {
		t.Fatal(err)
	}
	if letsIn(m, "") {
		t.Fatal("back out of Home mode: want the empty list to refuse")
	}
}
