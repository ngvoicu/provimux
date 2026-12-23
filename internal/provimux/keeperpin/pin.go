package keeperpin

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"sync/atomic"
	"unicode/utf8"

	"github.com/MoeForge/moego/ojson"
)

const Header = "X-Provimux-Keeper-Pin"
const Path = "/v1/provimux/keeper/messages"

// The protocols a keeper can pin, each on its one guarded path.
const (
	Messages      = "messages"
	Responses     = "responses"
	MessagesPath  = "/v1/provimux/keeper/messages"
	ResponsesPath = "/v1/provimux/keeper/responses"
)

// Protocols lists the protocols this gateway pins, as the protocol-3 model list
// advertises them.
func Protocols() []string { return []string{Messages, Responses} }

// PathProtocol returns the protocol of a guarded keeper path.
func PathProtocol(path string) (string, bool) {
	switch path {
	case MessagesPath:
		return Messages, true
	case ResponsesPath:
		return Responses, true
	}
	return "", false
}

const Refusal = "provimux_keeper_pin_refused"
const RefusalBody = `{"type":"error","error":{"type":"provimux_keeper_pin_refused","message":"The requested account cannot serve this conversation."}}`

var ErrRefused = errors.New("keeper pin admission refused")

type Quote struct {
	Marker string
	Entry  string
	Cache  string
}

func Values(headers http.Header, name string) (values []string) {
	for key, list := range headers {
		if strings.EqualFold(key, name) {
			values = append(values, list...)
		}
	}
	return values
}

func Parse(values []string) (quote Quote, ok bool) {
	if len(values) != 1 || len(values[0]) > 4096 {
		return quote, false
	}
	value := strings.Trim(values[0], " \t")
	marker, rest, hasParams := strings.Cut(value, ";")
	if !hasParams || !validMarker(marker) {
		return quote, false
	}
	quote.Marker = marker
	for {
		rest = strings.TrimLeft(rest, " ")
		name, input, equals := strings.Cut(rest, "=")
		if !equals || len(input) == 0 || input[0] != '"' {
			return Quote{}, false
		}
		var decoded strings.Builder
		i := 1
		for i < len(input) && input[i] != '"' {
			b := input[i]
			if b == '\\' {
				i++
				if i == len(input) || (input[i] != '"' && input[i] != '\\') {
					return Quote{}, false
				}
				b = input[i]
			}
			if b < 0x20 || b > 0x7e {
				return Quote{}, false
			}
			decoded.WriteByte(b)
			i++
		}
		if i >= len(input) || decoded.Len() == 0 {
			return Quote{}, false
		}
		switch {
		case name == "entry" && quote.Entry == "":
			quote.Entry = decoded.String()
		case name == "cache" && quote.Cache == "":
			quote.Cache = decoded.String()
		default:
			return Quote{}, false
		}
		rest = input[i+1:]
		if rest == "" {
			return quote, quote.Entry != ""
		}
		if rest[0] != ';' {
			return Quote{}, false
		}
		rest = rest[1:]
	}
}

func validMarker(s string) bool {
	if len(s) != 22 || (s[0] != 's' && s[0] != 'a') || s[1] != '.' {
		return false
	}
	for i := 2; i < len(s); i++ {
		b := s[i]
		if !(b >= 'a' && b <= 'z') && !(b >= '2' && b <= '7') {
			return false
		}
	}
	return true
}

type quoteKey struct{}

func WithQuote(ctx context.Context, quote Quote) context.Context {
	return context.WithValue(ctx, quoteKey{}, quote)
}

func RequestQuote(ctx context.Context) (Quote, bool) {
	quote, ok := ctx.Value(quoteKey{}).(Quote)
	return quote, ok
}

// Object accepts one valid object with unique members at every level.
func Object(raw []byte) (ojson.Result, bool) {
	if !utf8.Valid(raw) || !ojson.ValidBytes(raw) {
		return ojson.Result{}, false
	}
	value := ojson.ParseBytes(raw)
	return value, value.IsObject() && unique(value)
}

func unique(value ojson.Result) bool {
	seen := map[string]bool{}
	ok := true
	value.ForEach(func(key, child ojson.Result) bool {
		if value.IsObject() {
			name := key.String()
			if seen[name] {
				ok = false
				return false
			}
			seen[name] = true
		}
		if child.IsObject() || child.IsArray() {
			ok = unique(child)
		}
		return ok
	})
	return ok
}

// Terms describes the provider-recognized effective retention and service tier.
// Explicit only distinguishes a quoted 5m from an assertion of the wire default.
// Key is the Responses prompt_cache_key, which routes OpenAI's prompt cache.
// SessionID is OpenRouter's X-Session-Id, which keeps a conversation on the
// upstream provider that holds its cache.
type Terms struct {
	Retention string
	Tier      string
	Scope     string
	Key       string
	SessionID string
	Explicit  bool
}

type Wire struct {
	Model string
	// Host is the one upstream host the proved request went to, lower case
	// and without a port.
	Host   string
	Signer string
	// Workspace is the ChatGPT workspace a login's proved request named in its
	// one Chatgpt-Account-Id header; "" for every other credential.
	Workspace     string
	Terms         Terms
	Previous      string
	ValidTerminal atomic.Bool
}

type Attempt struct {
	// Admit runs at the actual model transport boundary. A nil callback observes
	// an ordinary attempt without giving it any new dispatch behavior.
	Admit    func(*Wire) bool
	Wire     *Wire
	Released func()
}

type attemptKey struct{}

func WithAttempt(ctx context.Context, attempt *Attempt) context.Context {
	return context.WithValue(ctx, attemptKey{}, attempt)
}

func CurrentAttempt(ctx context.Context) *Attempt {
	attempt, _ := ctx.Value(attemptKey{}).(*Attempt)
	return attempt
}

func Guarded(ctx context.Context) bool {
	return ctx != nil && CurrentAttempt(ctx) != nil && CurrentAttempt(ctx).Admit != nil
}

type observationKey struct{}

func WithObservation(ctx context.Context) context.Context {
	return context.WithValue(ctx, observationKey{}, true)
}

func Observing(ctx context.Context) bool {
	on, _ := ctx.Value(observationKey{}).(bool)
	return on
}
