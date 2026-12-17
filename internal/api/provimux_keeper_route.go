package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
)

func provimuxProtocolIngress(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, handlers.ConsumeProvimuxProtocol(r))
	})
}

const keeperBadHeader = `{"type":"error","error":{"type":"invalid_request_error","message":"Expected one valid X-Provimux-Keeper-Pin on a keeper route."}}`

func provimuxKeeperRequest(r *http.Request) bool {
	if r == nil || r.URL == nil || r.Method != http.MethodPost {
		return false
	}
	_, keeper := keeperpin.PathProtocol(r.URL.EscapedPath())
	return keeper
}

func provimuxReadingsRequest(c *gin.Context) bool {
	return c != nil && c.Request != nil && c.Request.Method == http.MethodGet &&
		(c.FullPath() == provimuxReadingsMetaPath || c.FullPath() == provimuxReadingsShardRoute)
}

// A local client request never sends through Home. Let its authenticated handler
// answer (the keeper's reserved refusal, the readings mirror's own codes) even
// when Home itself is unreachable. Readings mirror requests also default to
// Cache-Control: no-store so upstream auth/protocol/safe-mode errors are never stored.
func (s *Server) provimuxKeeperHomeHeartbeat() gin.HandlerFunc {
	ordinary := s.homeHeartbeatMiddleware()
	return func(c *gin.Context) {
		if provimuxReadingsRequest(c) {
			c.Header("Cache-Control", "no-store")
			c.Next()
			return
		}
		if provimuxKeeperRequest(c.Request) {
			c.Next()
			return
		}
		ordinary(c)
	}
}

// This runs before Gin can redirect a path or a middleware can forward it.
func provimuxKeeperIngress(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		values := keeperpin.Values(r.Header, keeperpin.Header)
		if len(values) != 0 && !provimuxKeeperRequest(r) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusBadRequest)
			_, _ = w.Write([]byte(keeperBadHeader))
			return
		}
		if provimuxKeeperRequest(r) {
			quote, ok := keeperpin.Parse(values)
			for name := range r.Header {
				if strings.EqualFold(name, keeperpin.Header) {
					delete(r.Header, name)
				}
			}
			if ok {
				r = r.WithContext(keeperpin.WithQuote(r.Context(), quote))
			}
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) provimuxKeeperQuote(c *gin.Context) {
	if _, ok := keeperpin.RequestQuote(c.Request.Context()); !ok {
		c.Abort()
		c.Data(http.StatusBadRequest, "application/json", []byte(keeperBadHeader))
		return
	}
	if cfg := s.getConfig(); cfg != nil && cfg.Home.Enabled {
		c.Abort()
		c.Data(http.StatusPreconditionFailed, "application/json", []byte(keeperpin.RefusalBody))
		return
	}
	c.Next()
}
