package api

import (
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	log "github.com/sirupsen/logrus"
)

// provimuxLogListenerScope says once, at start, when the API listens on every interface (server.host "", the
// default, 0.0.0.0 or ::), so that an operator sees that other machines can reach it and how to keep it local.
// The default bind itself is upstream's and stays as it is.
func provimuxLogListenerScope(cfg *config.Config) {
	if cfg == nil || !config.ProvimuxHostIsEveryInterface(cfg.Host) {
		return
	}
	log.Infof("listening on every interface, port %d: other machines that reach this one can reach the gateway; "+
		"set server.host: \"127.0.0.1\" to keep it to this machine", cfg.Port)
}
