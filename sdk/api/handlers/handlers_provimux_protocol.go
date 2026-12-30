package handlers

import (
	"context"
	"net/http"
	"strings"

	"github.com/gin-gonic/gin"
)

const (
	// ProvimuxProtocolHeader is the client opt-in negotiation header consumed at ingress.
	ProvimuxProtocolHeader = "X-Provimux-Protocol"
	// ProvimuxRequestIDHeader carries the server-generated logical turn UUID on negotiated HTTP answers.
	ProvimuxRequestIDHeader = "X-Provimux-Request-Id"
	// ProvimuxGatewayProtocol is the supported gateway protocol revision.
	ProvimuxGatewayProtocol = 3
	// ProvimuxAnsweredAttemptEvent is the SSE event name and WS sideband frame type for receipts.
	ProvimuxAnsweredAttemptEvent = "provimux.answered_attempt"
	// ProvimuxAnsweredAttemptField is the JSON member name for non-stream negotiated receipts.
	ProvimuxAnsweredAttemptField = "provimux_answered_attempt"
	// ProvimuxRequestIDField is the turn correlation field carried on the first negotiated WS event.
	ProvimuxRequestIDField = "provimux_request_id"
)

type provimuxProtocolState uint8

const (
	provimuxProtocolAbsent provimuxProtocolState = iota
	provimuxProtocolV3
	provimuxProtocolUnsupported
)

type provimuxProtocolContextKey struct{}

// ConsumeProvimuxProtocol parses and removes X-Provimux-Protocol from r at
// ingress before any routing, forwarding, or request-header middleware runs.
// It is idempotent so both the outer HTTP ingress wrapper and Gin middleware
// can safely call it.
func ConsumeProvimuxProtocol(r *http.Request) *http.Request {
	if r == nil {
		return nil
	}
	var values []string
	if r.Header != nil {
		for name, vals := range r.Header {
			if strings.EqualFold(name, ProvimuxProtocolHeader) {
				values = append(values, vals...)
				delete(r.Header, name)
			}
		}
	}
	if _, already := r.Context().Value(provimuxProtocolContextKey{}).(provimuxProtocolState); already {
		return r
	}
	state := provimuxProtocolAbsent
	if len(values) > 0 {
		if len(values) == 1 && strings.TrimSpace(values[0]) == "3" {
			state = provimuxProtocolV3
		} else {
			state = provimuxProtocolUnsupported
		}
	}
	return r.WithContext(context.WithValue(r.Context(), provimuxProtocolContextKey{}, state))
}

func provimuxProtocolStateOf(ctx context.Context) provimuxProtocolState {
	if ctx == nil {
		return provimuxProtocolAbsent
	}
	state, _ := ctx.Value(provimuxProtocolContextKey{}).(provimuxProtocolState)
	return state
}

// ProvimuxProtocolNegotiated reports whether the request negotiated protocol 3.
func ProvimuxProtocolNegotiated(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	return provimuxProtocolStateOf(c.Request.Context()) == provimuxProtocolV3
}

// ProvimuxProtocolNegotiatedContext reports whether ctx belongs to a protocol-3 request.
func ProvimuxProtocolNegotiatedContext(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	if provimuxProtocolStateOf(ctx) == provimuxProtocolV3 {
		return true
	}
	if g, ok := ctx.Value("gin").(*gin.Context); ok && g != nil {
		return ProvimuxProtocolNegotiated(g)
	}
	return false
}

// ProvimuxProtocolUnsupported reports whether the request carried an unsupported
// X-Provimux-Protocol value.
func ProvimuxProtocolUnsupported(c *gin.Context) bool {
	if c == nil || c.Request == nil {
		return false
	}
	return provimuxProtocolStateOf(c.Request.Context()) == provimuxProtocolUnsupported
}

// ProvimuxConsumeProtocolMiddleware consumes X-Provimux-Protocol on Gin
// requests (including tests that invoke engine.ServeHTTP directly).
func ProvimuxConsumeProtocolMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if c != nil && c.Request != nil {
			c.Request = ConsumeProvimuxProtocol(c.Request)
		}
		c.Next()
	}
}

// WriteProvimuxProtocolNotAcceptable writes HTTP 406 for an unsupported or
// unavailable protocol negotiation.
func WriteProvimuxProtocolNotAcceptable(c *gin.Context) {
	if c == nil {
		return
	}
	c.AbortWithStatusJSON(http.StatusNotAcceptable, ErrorResponse{
		Error: ErrorDetail{
			Message: "Unsupported X-Provimux-Protocol version; supported version is 3.",
			Type:    "invalid_request_error",
			Code:    "unsupported_protocol",
		},
	})
}

// ProvimuxRejectUnsupportedProtocolMiddleware rejects authenticated requests
// carrying an unsupported X-Provimux-Protocol revision with HTTP 406.
func ProvimuxRejectUnsupportedProtocolMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if ProvimuxProtocolUnsupported(c) {
			WriteProvimuxProtocolNotAcceptable(c)
			return
		}
		c.Next()
	}
}

// ProvimuxRejectProtocolMiddleware rejects authenticated requests carrying any
// X-Provimux-Protocol revision (including version 3) with HTTP 406 on routes
// that do not implement protocol-3 receipts or model-list framing.
func ProvimuxRejectProtocolMiddleware() gin.HandlerFunc {
	return func(c *gin.Context) {
		if ProvimuxProtocolUnsupported(c) || ProvimuxProtocolNegotiated(c) {
			WriteProvimuxProtocolNotAcceptable(c)
			return
		}
		c.Next()
	}
}

// StripProvimuxProtocolHeader removes any X-Provimux-Protocol header from hdr.
func StripProvimuxProtocolHeader(hdr http.Header) {
	if hdr == nil {
		return
	}
	for name := range hdr {
		if strings.EqualFold(name, ProvimuxProtocolHeader) {
			delete(hdr, name)
		}
	}
}
