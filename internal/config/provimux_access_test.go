package config

import (
	"strings"
	"testing"
)

// Provimux: access.allow-unauthenticated is accepted only with a loopback server.host; on any other listener the
// config is refused (the gateway does not start, a reload or a management write is not applied).
func TestProvimuxAllowUnauthenticatedNeedsLoopback(t *testing.T) {
	cases := []struct {
		name    string
		yaml    string
		allowed bool // the setting is on and accepted
		refused string
	}{
		{"loopback 127.0.0.1", "config-version: 8\nserver:\n  host: \"127.0.0.1\"\naccess:\n  allow-unauthenticated: true\n  api-keys: []\n", true, ""},
		{"loopback ::1", "config-version: 8\nserver:\n  host: \"::1\"\naccess:\n  allow-unauthenticated: true\n", true, ""},
		{"loopback [::1]", "config-version: 8\nserver:\n  host: \"[::1]\"\naccess:\n  allow-unauthenticated: true\n", true, ""},
		{"loopback localhost", "config-version: 8\nserver:\n  host: localhost\naccess:\n  allow-unauthenticated: true\n", true, ""},
		{"loopback 127.0.0.2", "config-version: 8\nserver:\n  host: 127.0.0.2\naccess:\n  allow-unauthenticated: true\n", true, ""},
		{"legacy layout on loopback", "host: 127.0.0.1\nallow-unauthenticated: true\n", true, ""},
		{"default host: every interface", "config-version: 8\naccess:\n  allow-unauthenticated: true\n", false, "listens on every interface"},
		{"empty host", "config-version: 8\nserver:\n  host: \"\"\naccess:\n  allow-unauthenticated: true\n", false, "listens on every interface"},
		{"0.0.0.0", "config-version: 8\nserver:\n  host: 0.0.0.0\naccess:\n  allow-unauthenticated: true\n", false, "listens on every interface"},
		{"::", "config-version: 8\nserver:\n  host: \"::\"\naccess:\n  allow-unauthenticated: true\n", false, "listens on every interface"},
		{"a LAN address", "config-version: 8\nserver:\n  host: 192.168.1.20\naccess:\n  allow-unauthenticated: true\n", false, `server.host is "192.168.1.20"`},
		{"a host name", "config-version: 8\nserver:\n  host: gateway.lan\naccess:\n  allow-unauthenticated: true\n", false, `server.host is "gateway.lan"`},
		{"legacy layout, every interface", "allow-unauthenticated: true\n", false, "listens on every interface"},
		{"off on every interface is fine", "config-version: 8\naccess:\n  allow-unauthenticated: false\n  api-keys: []\n", false, ""},
		{"unset on every interface is fine", "config-version: 8\naccess:\n  api-keys: []\n", false, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg, err := ParseConfigBytes([]byte(tc.yaml))
			if tc.refused != "" {
				if err == nil {
					t.Fatalf("parsed; want refused with %q", tc.refused)
				}
				for _, want := range []string{"access.allow-unauthenticated", tc.refused, `server.host: "127.0.0.1"`, "access.api-keys"} {
					if !strings.Contains(err.Error(), want) {
						t.Fatalf("error %q does not say %q", err, want)
					}
				}
				return
			}
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			if cfg.AllowUnauthenticated != tc.allowed {
				t.Fatalf("AllowUnauthenticated = %v, want %v", cfg.AllowUnauthenticated, tc.allowed)
			}
		})
	}
}

func TestProvimuxHostScope(t *testing.T) {
	for host, want := range map[string][2]bool{ // loopback, every interface
		"":            {false, true},
		" ":           {false, true},
		"0.0.0.0":     {false, true},
		"::":          {false, true},
		"[::]":        {false, true},
		"127.0.0.1":   {true, false},
		"::1":         {true, false},
		"LOCALHOST":   {true, false},
		"10.0.0.1":    {false, false},
		"example.com": {false, false},
	} {
		if got := [2]bool{ProvimuxHostIsLoopback(host), ProvimuxHostIsEveryInterface(host)}; got != want {
			t.Errorf("%q: loopback, every interface = %v, want %v", host, got, want)
		}
	}
}
