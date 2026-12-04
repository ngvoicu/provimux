package openai

import (
	"context"

	"github.com/gin-gonic/gin"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Provimux: who answered, on the Responses WebSocket (.github/provimux/design/answered-by.md 5.2). Each turn's
// response.created carries the provimux_* fields beside cpa_auth_kind, cpa_auth_provider and cpa_auth_host, from the
// one statement the turn's sink received. On protocol-3 negotiated connections the superseded provimux_* credential
// fields are replaced by provimux_request_id on response.created and the terminal provimux.answered_attempt sideband
// frame. Upstream provimux_* and provimux_request_id fields are always removed.

// removeResponsesWebsocketProvimux removes from a response.created event every provimux_* field of the statement and
// any provimux_request_id an upstream may have put there.
func removeResponsesWebsocketProvimux(payload []byte) []byte {
	for _, name := range logging.ProvimuxFieldNames() {
		if !ojson.GetBytesNoCopy(payload, name.Field).Exists() {
			continue
		}
		if removed, errDelete := ojson.DeleteBytes(payload, name.Field); errDelete == nil {
			payload = removed
		}
	}
	if ojson.GetBytesNoCopy(payload, handlers.ProvimuxRequestIDField).Exists() {
		if removed, errDelete := ojson.DeleteBytes(payload, handlers.ProvimuxRequestIDField); errDelete == nil {
			payload = removed
		}
	}
	return payload
}

// setResponsesWebsocketProvimuxRequestID carries the server-generated logical
// turn UUID on the first negotiated turn-specific WebSocket event.
func setResponsesWebsocketProvimuxRequestID(payload []byte, requestID string) []byte {
	if requestID == "" {
		return payload
	}
	if updated, errSet := ojson.SetBytes(payload, handlers.ProvimuxRequestIDField, requestID); errSet == nil {
		return updated
	}
	return payload
}

// setResponsesWebsocketProvimux puts on a response.created event the provimux_* fields of the turn's statement, as
// every transport sends them (logging.AuthStatement.OnTheWire), only when the event carries that statement's
// cpa_auth_* values: the fields are never written apart from the statement they belong to.
func setResponsesWebsocketProvimux(payload []byte, authStatement func() logging.AuthStatement) []byte {
	if authStatement == nil || !logging.ProvimuxAnsweredBy() {
		return payload
	}
	statement := authStatement().OnTheWire()
	if statement.Kind == "" {
		return payload
	}
	for _, field := range []struct{ name, value string }{
		{responsesWebsocketAuthKindField, statement.Kind},
		{responsesWebsocketAuthProviderField, statement.Provider},
		{responsesWebsocketAuthHostField, statement.Host},
	} {
		value := ojson.GetBytesNoCopy(payload, field.name)
		if (field.value == "") == value.Exists() || (field.value != "" && value.String() != field.value) {
			return payload
		}
	}
	for _, field := range statement.Provimux.Fields() {
		if named, errSet := ojson.SetBytes(payload, field.Field, field.Value); errSet == nil {
			payload = named
		}
	}
	return payload
}

// provimuxNoteResponsesWebsocketTurn hands the record the turn's statement once its response.created, carrying that
// statement's marker, has been written to the client (answered-by.md 4.4).
func provimuxNoteResponsesWebsocketTurn(c *gin.Context, eventType string, payload []byte, authStatement func() logging.AuthStatement) {
	if c == nil || eventType != "response.created" || authStatement == nil || !logging.ProvimuxAnsweredBy() {
		return
	}
	statement := authStatement()
	if account := statement.OnTheWire().Provimux.Account; account == "" || ojson.GetBytesNoCopy(payload, logging.ProvimuxAccountField).String() != account {
		return
	}
	logging.ProvimuxNoteWritten(statement)
}

// provimuxNoteNegotiatedWebsocketTurn records answered history once a
// negotiated WebSocket turn emits its confirmed provimux.answered_attempt frame.
func provimuxNoteNegotiatedWebsocketTurn(authStatement func() logging.AuthStatement) {
	if authStatement == nil || !logging.ProvimuxAnsweredBy() {
		return
	}
	logging.ProvimuxNoteWritten(authStatement())
}

// provimuxCalledName says on a call's context the name its client called, where the route passes the manager another
// (a speech call): the record of what answers said stands under the name called.
func provimuxCalledName(ctx context.Context, name string) context.Context {
	return coreauth.WithProvimuxCalledName(ctx, name)
}
