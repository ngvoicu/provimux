package management

import (
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
)

// Provimux: access.allow-unauthenticated holds only on a loopback listener, and a start refuses it on any other
// (internal/api/provimux_listener.go). A save that would put the config in that state answers 422 and writes
// nothing, so the console never writes a config the next start refuses. The start stays the authority. A config
// already in that state (edited by hand) can still be saved, so the console is never locked out; Home mode ignores
// the flag, here as at start.

// provimuxBoundListeners holds the listener the API server bound at start, per handler: a side table, so
// upstream's Handler is unchanged.
var provimuxBoundListeners sync.Map // *Handler -> provimuxBound

type provimuxBound struct {
	host     string // server.host as the start read it
	loopback bool   // whether the address bound is a loopback one
}

// ProvimuxListenerBound records the listener the API server bound at start: its server.host and whether the
// address is a loopback one.
func (h *Handler) ProvimuxListenerBound(host string, loopback bool) {
	if h != nil {
		provimuxBoundListeners.Store(h, provimuxBound{provimuxBareHost(host), loopback})
	}
}

// provimuxRefuseSave answers 422 and reports true when saving next would turn on allow-unauthenticated where the
// next start would not listen on loopback. The caller holds h.mu.
func (h *Handler) provimuxRefuseSave(c *gin.Context, next *config.Config) bool {
	if h.cfg != nil && h.cfg.Home.Enabled || !h.provimuxRefusedAtStart(next) || h.provimuxRefusedAtStart(h.cfg) {
		return false
	}
	c.JSON(http.StatusUnprocessableEntity, gin.H{"error": "invalid_config", "message": fmt.Sprintf(
		"access.allow-unauthenticated: true serves requests without a client key, so it is allowed only on a "+
			"loopback listener, and with server.host %q the next start would not listen on one. Set server.host: "+
			"\"127.0.0.1\" (or \"::1\"), or remove allow-unauthenticated and give each person a client key under "+
			"access.api-keys", next.Host)})
	return true
}

// provimuxRefuseSaveYAML is provimuxRefuseSave for a whole document, which upstream has already validated.
func (h *Handler) provimuxRefuseSaveYAML(c *gin.Context, body []byte) bool {
	next, err := config.ParseConfigBytes(body)
	return err == nil && h.provimuxRefuseSave(c, next)
}

// provimuxRefusedAtStart reports whether a start with cfg would refuse its allow-unauthenticated.
func (h *Handler) provimuxRefusedAtStart(cfg *config.Config) bool {
	return cfg != nil && cfg.AllowUnauthenticated && !h.provimuxLoopbackAtNextStart(cfg.Host)
}

// provimuxLoopbackAtNextStart reports whether a start would listen on loopback for server.host: as this start did
// when host is the one it bound (a hostname that resolved to loopback included), else only for a literal loopback
// host. Another hostname is not resolved, so it is not loopback.
func (h *Handler) provimuxLoopbackAtNextStart(host string) bool {
	host = provimuxBareHost(host)
	if value, ok := provimuxBoundListeners.Load(h); ok && value.(provimuxBound).host == host {
		return value.(provimuxBound).loopback
	}
	ip := net.ParseIP(host)
	return strings.EqualFold(host, "localhost") || ip != nil && ip.IsLoopback()
}

// provimuxBareHost is server.host as the listener reads it: trimmed, without one pair of brackets.
func provimuxBareHost(host string) string {
	host = strings.TrimSpace(host)
	if strings.HasPrefix(host, "[") && strings.HasSuffix(host, "]") {
		host = host[1 : len(host)-1]
	}
	return host
}
