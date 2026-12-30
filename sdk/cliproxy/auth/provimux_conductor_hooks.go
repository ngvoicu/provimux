package auth

import (
	"context"
	"net/url"
	"strings"

	"github.com/MoeForge/moego/ojson"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/logging"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
	"golang.org/x/net/idna"
)

// Provimux: what the conductor's upstream files (classification.go, conductor_execution.go, conductor_stream.go) call.

// baseURLHost returns the host of an API key's base URL in ASCII, lower case: only the host (no credentials, port,
// path or query, since a path can carry an account ID); an internationalised host in its IDNA form
// (bücher.example: xn--bcher-kva.example). ok is false when there is a base URL whose host cannot be given: it does
// not parse, has no host (a URL without a scheme), or does not convert. A login, or a key without a base URL, has no
// host and ok is true.
func (a *Auth) baseURLHost() (host string, ok bool) {
	if a == nil || a.Attributes == nil || a.AuthKind() != AuthKindAPIKey {
		return "", true
	}
	raw := strings.TrimSpace(a.Attributes["base_url"])
	if raw == "" {
		return "", true
	}
	parsed, errParse := url.Parse(raw)
	if errParse != nil {
		return "", false
	}
	host = strings.ToLower(parsed.Hostname())
	if host == "" {
		return "", false
	}
	if !isASCII(host) {
		// An ASCII host is not passed through IDNA: its strict profile rejects valid names (my_gateway.internal, ::1).
		converted, errConvert := idna.Lookup.ToASCII(host)
		if errConvert != nil {
			return "", false
		}
		host = converted
	}
	for i := 0; i < len(host); i++ {
		if host[i] < 0x21 || host[i] > 0x7e {
			return "", false
		}
	}
	return host, true
}

func isASCII(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] >= 0x80 {
			return false
		}
	}
	return true
}

// BaseURLHost returns the host of an API key's base URL in ASCII (see baseURLHost), or "" for a login, a key without
// one, or a base URL whose host cannot be given. The model accounts list and the X-CPA-AUTH-HOST response header both
// use it, so they cannot disagree.
func (a *Auth) BaseURLHost() string {
	host, _ := a.baseURLHost()
	return host
}

// AuthStatement returns, as one statement, what names this credential to a client: its kind, its provider and, for
// an API key with a base URL, the host (BaseURLHost). It is the zero statement for a key whose base URL has no host
// that can be given: such a key is never stated as a key without a base URL.
func (a *Auth) AuthStatement() logging.AuthStatement {
	if a == nil {
		return logging.AuthStatement{}
	}
	host, ok := a.baseURLHost()
	if !ok {
		return logging.AuthStatement{}
	}
	return logging.AuthStatement{Kind: a.AuthKind(), Provider: a.Provider, Host: host, Provimux: logging.ProvimuxAnswer{Account: a.ProvimuxAccountMarker()}}
}

// publishAnsweredAuthMetadata states, in one call to AnsweredAuthCallbackMetadataKey, who produced the response an
// Execute, ExecuteCount or ExecuteStream call returns: it is called once per call that returns a response, at that
// return (an execution or count returned, a stream passed its bootstrap), and never at a selection or for a call that
// returns an error. auth must be the credential the attempt went out with (prepared, where preparation replaced it),
// and attemptCtx the attempt's context. Only a response an upstream produced, and whose bytes did not come out of
// plugin code, names a credential: when the attempt's tracker records no upstream exchange (a count the proxy
// estimated itself), or records that plugin code produced or was handed the attempt's bytes (a provider plugin
// executed the attempt, or a plugin response translator or normalizer was handed its response:
// cliproxyexecutor.MarkPluginBytes), the callback receives three empty values.
func publishAnsweredAuthMetadata(attemptCtx context.Context, meta map[string]any, auth *Auth) {
	if len(meta) == 0 {
		return
	}
	callback, ok := meta[cliproxyexecutor.AnsweredAuthCallbackMetadataKey].(func(kind, provider, host string))
	if !ok || callback == nil {
		return
	}
	var statement logging.AuthStatement
	if auth != nil && cliproxyexecutor.UpstreamAnswered(attemptCtx) {
		statement = auth.AuthStatement()
	}
	callback(statement.Kind, statement.Provider, statement.Host)
	publishProvimuxAnswer(attemptCtx, meta, auth, statement) // Provimux: the whole statement (answered-by.md 5)
}

// stopReasons are the reasons the incomplete ends seen in a stream gave: the output limit the request set, which leaves
// a whole and billable answer, or any other.
type stopReasons struct {
	maxOutputTokens bool
	other           bool
}

// note records the reason of a terminal object that jsonObjectCompletionFlags found incomplete.
func (r *stopReasons) note(data []byte, completed, incomplete bool) {
	switch {
	case !incomplete:
	case !completed && isResponsesMaxOutputTokensIncompleteJSON(data):
		r.maxOutputTokens = true
	default:
		r.other = true
	}
}

// observeChunk is Observe for a stream chunk. A chunk marked incomplete without the output limit in its own payload
// stopped for another reason.
func (s *streamCompletionTracker) observeChunk(chunk cliproxyexecutor.StreamChunk) (completed, incomplete bool) {
	before := s.stopReasons
	s.stopReasons = stopReasons{}
	completed, incomplete = s.Observe(chunk.Payload)
	if chunk.Incomplete && !s.maxOutputTokens {
		s.other = true
	}
	s.maxOutputTokens = s.maxOutputTokens || before.maxOutputTokens
	s.other = s.other || before.other
	return completed, incomplete
}

// settle ends the usage of the attempt behind a stream, if the caller gave its context: confirmed when the answer came
// whole, or stopped only at the output limit.
func (s *streamCompletionTracker) settle(ctx context.Context, attempt []context.Context, failed, completed bool) {
	if len(attempt) == 0 {
		return
	}
	confirmed := !failed && !s.other && (completed || s.maxOutputTokens) && (ctx == nil || ctx.Err() == nil)
	cliproxyexecutor.ProvimuxFinishDispatch(attempt[0], confirmed)
}

func isResponsesMaxOutputTokensIncompleteJSON(payload []byte) bool {
	if len(payload) == 0 || !ojson.ValidBytes(payload) {
		return false
	}
	root := ojson.ParseBytes(payload)
	if !root.IsObject() {
		return false
	}
	var respResult ojson.Result
	typeCount, respCount := 0, 0
	typeOK, invalid := false, false
	root.ForEach(func(key, value ojson.Result) bool {
		switch key.String() {
		case "type":
			typeCount++
			if value.Type != ojson.String {
				invalid = true
				return false
			}
			switch strings.TrimSpace(value.String()) {
			case "response.incomplete", "response.completed", "response.done":
				typeOK = true
			default:
				invalid = true
				return false
			}
		case "error", "candidates":
			if value.Type != ojson.Null {
				invalid = true
				return false
			}
		case "status":
			if value.Type != ojson.String {
				invalid = true
				return false
			}
			if st := strings.ToLower(strings.TrimSpace(value.String())); st != "" && st != "incomplete" {
				invalid = true
				return false
			}
		case "response":
			respCount++
			respResult = value
		}
		return true
	})
	if invalid || typeCount != 1 || !typeOK || respCount != 1 || !respResult.IsObject() {
		return false
	}
	var detailsResult ojson.Result
	detailsCount := 0
	respResult.ForEach(func(key, value ojson.Result) bool {
		switch key.String() {
		case "error", "candidates":
			if value.Type != ojson.Null {
				invalid = true
				return false
			}
		case "status":
			if value.Type != ojson.String {
				invalid = true
				return false
			}
			if st := strings.ToLower(strings.TrimSpace(value.String())); st != "" && st != "incomplete" {
				invalid = true
				return false
			}
		case "incomplete_details":
			detailsCount++
			detailsResult = value
		}
		return true
	})
	if invalid || detailsCount != 1 || !detailsResult.IsObject() {
		return false
	}
	reasonCount := 0
	reasonOK := false
	detailsResult.ForEach(func(key, value ojson.Result) bool {
		if key.String() == "reason" {
			reasonCount++
			reasonOK = value.Type == ojson.String && strings.TrimSpace(value.String()) == "max_output_tokens"
		}
		return true
	})
	return reasonCount == 1 && reasonOK
}
