package api

import (
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	configaccess "github.com/router-for-me/CLIProxyAPI/v8/internal/access/config_access"
	managementHandlers "github.com/router-for-me/CLIProxyAPI/v8/internal/api/handlers/management"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	sdkaccess "github.com/router-for-me/CLIProxyAPI/v8/sdk/access"
	logtest "github.com/sirupsen/logrus/hooks/test"
)

func TestProvimuxListenAddress(t *testing.T) {
	for host, want := range map[string]string{
		"": ":18517", "127.0.0.1": "127.0.0.1:18517", "::1": "[::1]:18517", "[::1]": "[::1]:18517",
		"::": "[::]:18517", "localhost": "localhost:18517", " 10.0.0.2 ": "10.0.0.2:18517",
	} {
		if got := provimuxListenAddress(host, 18517); got != want {
			t.Errorf("%q: %q, want %q", host, got, want)
		}
	}
}

func tcpAddr(ip string) net.Addr { return &net.TCPAddr{IP: net.ParseIP(ip), Port: 18517} }

// Provimux: what the bound listener decides at start, for access.allow-unauthenticated and for a Home node.
func TestProvimuxDecideListenerAccess(t *testing.T) {
	t.Cleanup(configaccess.ResetDecisionForTests)
	cases := []struct {
		name    string
		cfg     config.Config
		addr    string
		refused string // part of the error; "" starts
	}{
		{"no opt-in, every interface", config.Config{}, "::", ""},
		{"opt-in on 127.0.0.1", config.Config{SDKConfig: config.SDKConfig{AllowUnauthenticated: true}}, "127.0.0.1", ""},
		{"opt-in on ::1", config.Config{SDKConfig: config.SDKConfig{AllowUnauthenticated: true}}, "::1", ""},
		{"opt-in on every interface", config.Config{SDKConfig: config.SDKConfig{AllowUnauthenticated: true}}, "0.0.0.0", "access.allow-unauthenticated"},
		{"opt-in on a LAN address", config.Config{SDKConfig: config.SDKConfig{AllowUnauthenticated: true}}, "192.168.1.20", "listens on 192.168.1.20:18517"},
		{"Home on loopback", config.Config{Home: config.HomeConfig{Enabled: true}}, "127.0.0.1", ""},
		{"Home on every interface", config.Config{Home: config.HomeConfig{Enabled: true}}, "::", "home.allow-lan: true"},
		{"Home on a LAN address", config.Config{Home: config.HomeConfig{Enabled: true}}, "10.0.0.5", "without a client key"},
		{"Home off loopback with allow-lan", config.Config{Home: config.HomeConfig{Enabled: true, AllowLAN: true}}, "10.0.0.5", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			configaccess.ResetDecisionForTests()
			s := &Server{accessManager: sdkaccess.NewManager()}
			err := s.provimuxDecideListenerAccess(&tc.cfg, tcpAddr(tc.addr))
			if tc.refused == "" {
				if err != nil {
					t.Fatalf("refused: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.refused) {
				t.Fatalf("err %v, want it to say %q", err, tc.refused)
			}
		})
	}
}

// One line at start when the API listens on every interface, saying how to keep it to this machine.
func TestProvimuxLogListenerScope(t *testing.T) {
	t.Cleanup(configaccess.ResetDecisionForTests)
	hook := logtest.NewGlobal()
	defer hook.Reset()
	for addr, want := range map[string]bool{"::": true, "0.0.0.0": true, "127.0.0.1": false, "::1": false, "192.168.1.20": false} {
		hook.Reset()
		if err := (&Server{}).provimuxDecideListenerAccess(&config.Config{}, tcpAddr(addr)); err != nil {
			t.Fatal(err)
		}
		found := false
		for _, entry := range hook.AllEntries() {
			if strings.Contains(entry.Message, "listening on every interface") && strings.Contains(entry.Message, `server.host: "127.0.0.1"`) {
				found = true
			}
		}
		if found != want {
			t.Errorf("%s: every-interface line %v, want %v", addr, found, want)
		}
	}
}

// The start tells the management API what it bound: a hostname that resolved to loopback may then carry
// access.allow-unauthenticated in a save, which with no start recorded is refused (a hostname is not resolved there).
func TestProvimuxListenerRecordedForSaves(t *testing.T) {
	t.Cleanup(configaccess.ResetDecisionForTests)
	gin.SetMode(gin.TestMode)
	path := filepath.Join(t.TempDir(), "config.yaml")
	closed := "config-version: 8\nserver:\n  host: gateway.local\n  port: 8317\naccess:\n  allow-unauthenticated: false\n  api-keys: [\"sk-listener\"]\n"
	if err := os.WriteFile(path, []byte(closed), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	s := &Server{accessManager: sdkaccess.NewManager(), mgmt: managementHandlers.NewHandler(cfg, path, nil)}
	router := gin.New()
	router.PUT("/v0/management/config.yaml", s.mgmt.PutConfigYAML)
	open := strings.Replace(closed, "allow-unauthenticated: false", "allow-unauthenticated: true", 1)
	save := func() int {
		rec := httptest.NewRecorder()
		router.ServeHTTP(rec, httptest.NewRequest(http.MethodPut, "/v0/management/config.yaml", strings.NewReader(open)))
		return rec.Code
	}
	if code := save(); code != http.StatusUnprocessableEntity {
		t.Fatalf("no start recorded: %d, want 422", code)
	}
	if err := s.provimuxDecideListenerAccess(cfg, tcpAddr("127.0.0.1")); err != nil {
		t.Fatal(err)
	}
	if code := save(); code != http.StatusOK {
		t.Fatalf("started on loopback as gateway.local: %d, want 200", code)
	}
}
