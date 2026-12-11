package api

import (
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
)

// Provimux: the read-only v2 readings mirror (.github/provimux/design/prices-and-cache.md 6.4). A client key reads
// the providers.dev snapshot the gateway holds, byte for byte: /meta, and the readings of one provider of its fixed
// set. Nothing is fetched on a request; what is not held is answered 404 or 503.

// The mirror's routes, as registered on /v1 and matched by the Home-heartbeat gate (provimuxReadingsRequest).
const (
	provimuxReadingsMetaPath   = "/v1/provimux/readings/v2/meta"
	provimuxReadingsShardRoute = "/v1/provimux/readings/v2/readings/:provider"
)

// provimuxReadingsMeta is GET /v1/provimux/readings/v2/meta.
func (s *Server) provimuxReadingsMeta(c *gin.Context) {
	catalog, ok := s.provimuxReadingsHeld(c)
	if !ok {
		return
	}
	meta, _ := catalog.RawMeta()
	provimuxServeReading(c, catalog.Snapshot(), meta)
}

// provimuxReadingsProvider is GET /v1/provimux/readings/v2/readings/:provider.
func (s *Server) provimuxReadingsProvider(c *gin.Context) {
	catalog, ok := s.provimuxReadingsHeld(c)
	if !ok {
		return
	}
	id := c.Param("provider")
	if !readings.ValidProvider(id) {
		provimuxReadingsError(c, http.StatusNotFound, "not_found", "No provider has this ID.")
		return
	}
	shard, held := catalog.RawProvider(id)
	if !held {
		provimuxReadingsError(c, http.StatusNotFound, "reading_not_cached", "This gateway holds no readings for this provider.")
		return
	}
	provimuxServeReading(c, catalog.Snapshot(), shard)
}

// provimuxReadingsHeld answers the refusals both paths share and otherwise returns the held catalog, which holds
// a raw /meta.
func (s *Server) provimuxReadingsHeld(c *gin.Context) (*readings.Catalog, bool) {
	if c.Request.URL.RawQuery != "" {
		provimuxReadingsError(c, http.StatusBadRequest, "invalid_parameters", "This resource accepts no query parameters.")
		return nil, false
	}
	if cfg := s.getConfig(); cfg == nil || !cfg.Models.PublishedListsOn() || cfg.Home.Enabled {
		provimuxReadingsError(c, http.StatusServiceUnavailable, "readings_disabled", "This gateway does not read providers.dev.")
		return nil, false
	}
	var catalog *readings.Catalog
	if s.handlers != nil && s.handlers.AuthManager != nil {
		catalog = s.handlers.AuthManager.ProvimuxCatalog()
	}
	if _, held := catalog.RawMeta(); !held {
		c.Header("Retry-After", "30")
		provimuxReadingsError(c, http.StatusServiceUnavailable, "readings_unavailable", "This gateway holds no readings yet.")
		return nil, false
	}
	return catalog, true
}

// provimuxServeReading answers with a held asset: 304 when If-None-Match names its validator, else its bytes as
// received. 200 carries Content-Type; 304 omits it to match Go net/http wire delivery.
func provimuxServeReading(c *gin.Context, snapshot readings.Snapshot, asset readings.RawAsset) {
	c.Header("Cache-Control", "private, no-cache")
	c.Header("X-Content-Type-Options", "nosniff")
	c.Header("X-Dataset-Version", snapshot.DatasetVersion)
	c.Header("X-Dataset-Generated-At", string(snapshot.GeneratedAt))
	if asset.ETag != nil {
		c.Header("ETag", *asset.ETag)
	}
	if provimuxReadingMatches(c.Request.Header.Values("If-None-Match"), asset.ETag) {
		c.Status(http.StatusNotModified)
		return
	}
	c.Data(http.StatusOK, "application/json; charset=utf-8", asset.Body)
}

// provimuxReadingMatches is If-None-Match's weak comparison with a held validator (RFC 9110 §8.8.3 / §13.1.2):
// commas inside double quotes belong to the entity-tag and do not split tokens, with no backslash unescaping.
// An asset held without a validator never matches, and an unclosed quote stops cleanly without matching.
func provimuxReadingMatches(header []string, etag *string) bool {
	if etag == nil || *etag == "" {
		return false
	}
	opaque := strings.TrimPrefix(*etag, "W/")
	if opaque == "" {
		return false
	}
	for _, line := range header {
		inQuotes := false
		start := 0
		for i := 0; i <= len(line); i++ {
			if i < len(line) {
				if line[i] == '"' {
					inQuotes = !inQuotes
					continue
				}
				if line[i] != ',' || inQuotes {
					continue
				}
			} else if inQuotes {
				break
			}
			switch strings.TrimSpace(line[start:i]) {
			case "*", opaque, "W/" + opaque:
				return true
			}
			start = i + 1
		}
	}
	return false
}

// provimuxReadingsError answers in the mirror's error shape. An error is never stored.
func provimuxReadingsError(c *gin.Context, status int, code, message string) {
	c.Header("Cache-Control", "no-store")
	c.JSON(status, gin.H{"error": gin.H{"code": code, "message": message}})
}
