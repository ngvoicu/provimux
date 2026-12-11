package api

import (
	"fmt"
	"net"
	"strconv"
	"strings"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/access"
	configaccess "github.com/router-for-me/CLIProxyAPI/v8/internal/access/config_access"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	log "github.com/sirupsen/logrus"
)

// provimuxListenAddress is server.host and server.port as an address net.Listen takes: an IPv6 host, bare (::1)
// or bracketed ([::1]), is bracketed once (upstream's "%s:%d" gave "::1:8317", "too many colons in address").
func provimuxListenAddress(host string, port int) string {
	host = strings.TrimSpace(host)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return net.JoinHostPort(host, strconv.Itoa(port))
}

// provimuxListenerIsLoopback reports whether the bound address is a loopback one (127.x, ::1). An unspecified
// address (every interface) or any other one can be reached from other machines.
func provimuxListenerIsLoopback(addr net.Addr) bool {
	tcp, ok := addr.(*net.TCPAddr)
	return ok && tcp.IP != nil && tcp.IP.IsLoopback()
}

// provimuxDecideListenerAccess runs once, right after the API listener is bound, and decides from the address
// really bound (not the config's host, and never again at a reload):
//   - a Home node, which answers requests without a client key, refuses to start off loopback unless
//     home.allow-lan is set;
//   - access.allow-unauthenticated is refused off loopback; on loopback it holds for this process;
//   - one line when the API listens on every interface;
//   - the management API learns the listener, so a save it would refuse here answers 422 instead.
//
// It returns an error when the gateway must not start.
func (s *Server) provimuxDecideListenerAccess(cfg *config.Config, addr net.Addr) error {
	if cfg == nil {
		return nil
	}
	loopback := provimuxListenerIsLoopback(addr)
	s.mgmt.ProvimuxListenerBound(cfg.Host, loopback)
	if tcp, ok := addr.(*net.TCPAddr); ok && tcp.IP.IsUnspecified() {
		log.Infof("listening on every interface (%s): other machines that reach this one can reach the gateway; "+
			"set server.host: \"127.0.0.1\" to keep it to this machine", addr)
	}
	if cfg.Home.Enabled {
		if !loopback && !cfg.Home.AllowLAN {
			return fmt.Errorf("Home mode: this node answers API requests without a client key, and it listens on %s, "+
				"which other machines can reach: anyone who reaches it could use its accounts. Set server.host: "+
				"\"127.0.0.1\", or set home.allow-lan: true (-home-allow-lan with -home-jwt) to accept requests from "+
				"the network without a key", addr)
		}
		return nil
	}
	if cfg.AllowUnauthenticated && !loopback {
		return fmt.Errorf("access.allow-unauthenticated: true serves requests without a client key, so it is allowed "+
			"only on a loopback listener, and the gateway listens on %s. Set server.host: \"127.0.0.1\" (or \"::1\"), "+
			"or remove allow-unauthenticated and give each person a client key under access.api-keys", addr)
	}
	allowed := cfg.AllowUnauthenticated && loopback
	configaccess.DecideAtStart(allowed)
	if allowed { // the providers registered before the start refuse an empty list; open them now
		if _, err := access.ApplyAccessProviders(s.accessManager, cfg, cfg); err != nil {
			return err
		}
	}
	return nil
}
