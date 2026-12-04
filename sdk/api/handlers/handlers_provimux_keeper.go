package handlers

import (
	"context"

	"github.com/MoeForge/moego/ojson"
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	executor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	session "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/session"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const keeperTurnKey = "provimux.keeper.messages.turn"

func (h *BaseAPIHandler) ProvimuxKeeperTurn(c *gin.Context, original []byte) *coreauth.KeeperTurn {
	if h.AuthManager == nil || !logging.ProvimuxAnsweredBy() {
		return nil
	}
	model := ojson.GetBytesNoCopy(original, "model")
	if model.Type != ojson.String || len(model.String()) > 1024 {
		return nil
	}
	id, valid := session.ProvimuxKeeperIdentity(c.Request.Header, original)
	return h.AuthManager.ProvimuxKeeperTurn(requestCallerScope(c), model.String(), id, valid)
}

func (h *BaseAPIHandler) ObserveProvimuxKeeperTurn(c *gin.Context, original []byte) *coreauth.KeeperTurn {
	if c.FullPath() != "/v1/messages" {
		return nil
	}
	turn := h.ProvimuxKeeperTurn(c, original)
	if turn != nil {
		c.Set(keeperTurnKey, turn)
	}
	return turn
}

func ObservedProvimuxKeeperTurn(c *gin.Context) *coreauth.KeeperTurn {
	if c == nil {
		return nil
	}
	value, _ := c.Get(keeperTurnKey)
	turn, _ := value.(*coreauth.KeeperTurn)
	return turn
}

func WithKeeperMessagesObservation(c *gin.Context, ctx context.Context) context.Context {
	if ObservedProvimuxKeeperTurn(c) != nil {
		return keeperpin.WithObservation(ctx)
	}
	return ctx
}

func offerProvimuxKeeperWinner(c *gin.Context, statement logging.AuthStatement) {
	if turn := ObservedProvimuxKeeperTurn(c); turn != nil {
		winner, _ := statement.Provimux.KeeperWinner.(*coreauth.KeeperWinner)
		turn.SetWinner(winner)
	}
}

// ExecuteProvimuxKeeperMessages shares the native route's access and request
// options. It takes the constrained dispatch before any pluggable route code.
func (h *BaseAPIHandler) ExecuteProvimuxKeeperMessages(ctx context.Context, turn *coreauth.KeeperTurn, quote keeperpin.Quote, model string, body []byte, alt string, stream bool, released func()) (coreauth.KeeperResult, error) {
	if turn == nil || h.AuthManager == nil || h.AuthManager.HomeEnabled() {
		return coreauth.KeeperResult{}, keeperpin.ErrRefused
	}
	providers, normalized, routeErr := h.providersForExecution(model, model, false, modelRouteDecision{}, modelExecutionOptions{})
	if routeErr != nil {
		return coreauth.KeeperResult{}, keeperpin.ErrRefused
	}
	providers = adjustExecutionProvidersForEntryProtocol(translator.FormatClaude.String(), providers)
	meta := requestExecutionMetadata(ctx)
	meta[executor.RequestedModelMetadataKey] = model
	setReasoningEffortMetadata(meta, translator.FormatClaude.String(), normalized, body)
	setServiceTierMetadata(meta, body)
	setGenerateMetadata(meta, body)
	opts := executor.Options{
		Stream: stream, Alt: alt, SourceFormat: translator.FormatClaude, ResponseFormat: translator.FormatClaude,
		OriginalRequest: body, Headers: modelExecutionHeaders(ctx, nil), Query: modelExecutionQuery(ctx, nil), Metadata: meta,
	}
	ctx = coreauth.WithFreshRequestContinuitySession(enrichContextWithSessionHierarchy(ctx, opts.Headers, body, meta))
	return h.AuthManager.ExecuteKeeperMessages(ctx, turn, providers, executor.Request{Model: normalized, Payload: body}, opts, quote, released)
}
