package config

import (
	"fmt"
	"net"
	"strings"
)

// Provimux: access.allow-unauthenticated. Upstream treats an empty access.api-keys as "no authentication":
// removing the last client key opened the gateway to everyone who reaches it. In Provimux an empty list refuses
// every request (internal/access/config_access), and serving without client keys takes this explicit setting,
// which is accepted only with a listener that other machines cannot reach.

// ProvimuxHostIsLoopback reports whether server.host binds only this machine: a loopback address (127.0.0.1,
// any 127.x, ::1) or localhost. The empty host, 0.0.0.0 and :: bind every interface; any other name or address
// can be reached from elsewhere.
func ProvimuxHostIsLoopback(host string) bool {
	h := strings.TrimSpace(host)
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	if h == "" {
		return false
	}
	if strings.EqualFold(h, "localhost") {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

// ProvimuxHostIsEveryInterface reports whether server.host binds every interface (the default "").
func ProvimuxHostIsEveryInterface(host string) bool {
	h := strings.TrimSpace(host)
	h = strings.TrimSuffix(strings.TrimPrefix(h, "["), "]")
	if h == "" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsUnspecified()
}

// provimuxValidateAccess refuses access.allow-unauthenticated on a listener other machines can reach. It runs
// wherever the config is read (start, reload, a management write), so such a config never starts or is saved.
func (cfg *Config) provimuxValidateAccess() error {
	if cfg == nil || !cfg.AllowUnauthenticated || ProvimuxHostIsLoopback(cfg.Host) {
		return nil
	}
	where := fmt.Sprintf("server.host is %q", cfg.Host)
	if ProvimuxHostIsEveryInterface(cfg.Host) {
		where += ", which listens on every interface"
	}
	return fmt.Errorf("access.allow-unauthenticated: true serves requests without a client key, so it is allowed only "+
		"on a listener this machine alone reaches, and %s. Set server.host: \"127.0.0.1\", or remove "+
		"allow-unauthenticated and give each person a client key under access.api-keys", where)
}
