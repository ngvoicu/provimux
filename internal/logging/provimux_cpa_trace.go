package logging

import (
	"strings"

	"github.com/gin-gonic/gin"
)

// Provimux: the credential statement beside upstream's trace ID (cpa_trace.go). The trace state holds it, the routes
// offer and confirm it, and the trace response writer puts it on the response headers.

// CPAAuthKindHeader is the downstream response header naming the kind of credential that served the request:
// "oauth" for a subscription login, "apikey" for an API key.
const CPAAuthKindHeader = "X-CPA-AUTH-KIND"

// CPAAuthProviderHeader is the downstream response header naming the provider of the credential that served the
// request, as the model accounts list gives it: two credentials of one kind serving one model (a Claude login and a
// Devin login) are different services, with prompt caches that are not shared.
const CPAAuthProviderHeader = "X-CPA-AUTH-PROVIDER"

// CPAAuthHostHeader is the downstream response header naming the host of the base URL of the API key that served the
// request, as the model accounts list gives it; absent for a login or a key without a base URL.
const CPAAuthHostHeader = "X-CPA-AUTH-HOST"

// AuthStatement says which credential produced a response: its kind ("oauth" or "apikey"), its provider and, for an
// API key with a base URL, the host. It is one statement, set by one call and read as one: a response carries the
// whole statement or none of it.
type AuthStatement struct {
	Kind     string
	Provider string
	Host     string
	Provimux ProvimuxAnswer // Provimux: the account's marker (answered-by.md); sent only with the three
}

// OnTheWire returns the statement as every transport sends it, response headers and websocket fields alike: whole,
// or the zero statement. It is whole when the kind is "oauth" or "apikey", there is a provider, and the host is empty
// or printable ASCII (Auth.AuthStatement gives an internationalised host in its IDNA form). The provider is sent byte
// for byte, except that a byte outside printable ASCII, a space or "%" is written as "%" and two upper-case hex digits:
// every built-in provider name goes out unchanged, and a header and a JSON field carry the same value. The kind is
// never sent alone: a client reads a kind without a provider as an older proxy and guesses the credential.
func (s AuthStatement) OnTheWire() AuthStatement {
	if (s.Kind != "oauth" && s.Kind != "apikey") || s.Provider == "" || !printableASCII(s.Host) {
		return AuthStatement{}
	}
	return AuthStatement{Kind: s.Kind, Provider: encodeProvider(s.Provider), Host: s.Host, Provimux: s.Provimux.onTheWire()}
}

// encodeProvider writes each byte <= 0x20, >= 0x7F or "%" of a provider as "%" and two upper-case hex digits.
func encodeProvider(provider string) string {
	const hex = "0123456789ABCDEF"
	var encoded strings.Builder
	for i := 0; i < len(provider); i++ {
		b := provider[i]
		if b <= 0x20 || b >= 0x7f || b == '%' {
			encoded.WriteByte('%')
			encoded.WriteByte(hex[b>>4])
			encoded.WriteByte(hex[b&0x0f])
			continue
		}
		encoded.WriteByte(b)
	}
	return encoded.String()
}

func printableASCII(value string) bool {
	for i := 0; i < len(value); i++ {
		if value[i] < 0x20 || value[i] > 0x7e {
			return false
		}
	}
	return true
}

// cpaAuthStatements are the credential statements of one request, in its trace state.
type cpaAuthStatements struct {
	// offered is the statement handed over with the result the execution layer last returned on this request. It
	// names nothing by itself: a route confirms it where it writes that result.
	offered AuthStatement
	// confirmed is the statement a route confirmed at the write of its answer's first byte: the only statement the
	// response headers carry.
	confirmed AuthStatement
	// provimuxNegotiated marks a protocol-3 negotiated request whose HTTP headers carry
	// X-Provimux-Request-Id in place of superseded X-Provimux-* credential headers.
	provimuxNegotiated   bool
	provimuxRequestID    string
	provimuxReceiptNoted bool
}

func trimmedAuthStatement(statement AuthStatement) AuthStatement {
	return AuthStatement{Kind: strings.TrimSpace(statement.Kind), Provider: strings.TrimSpace(statement.Provider), Host: strings.TrimSpace(statement.Host), Provimux: statement.Provimux.trimmed()}
}

func (s *cpaTraceState) offer(statement AuthStatement) {
	if s == nil {
		return
	}
	statement = trimmedAuthStatement(statement)
	s.mu.Lock()
	s.offered = statement
	s.confirmed = AuthStatement{}
	s.mu.Unlock()
}

func (s *cpaTraceState) confirmOffer() {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.confirmed = s.offered
	s.mu.Unlock()
}

func (s *cpaTraceState) confirm(statement AuthStatement) {
	if s == nil {
		return
	}
	statement = trimmedAuthStatement(statement)
	s.mu.Lock()
	s.confirmed = statement
	s.mu.Unlock()
}

func (s *cpaTraceState) getConfirmed() AuthStatement {
	if s == nil {
		return AuthStatement{}
	}
	s.mu.RLock()
	statement := s.confirmed
	s.mu.RUnlock()
	return statement
}

// OfferGinCPAAuthStatement hands over the statement of the result the execution layer returns on this request (an
// empty statement withdraws an earlier one). An offer names nothing: it withdraws any confirmed statement, and the
// response headers carry it only once a route confirms it with ConfirmGinCPAAuthOffer.
func OfferGinCPAAuthStatement(c *gin.Context, statement AuthStatement) {
	ginCPATraceState(c).offer(statement)
}

// ConfirmGinCPAAuthOffer confirms the statement last offered on this request. A route calls it immediately before it
// writes the first byte of the result that statement was offered with, with nothing between that can write: the
// response headers committed by that write carry the statement. After the headers are committed it has no effect.
func ConfirmGinCPAAuthOffer(c *gin.Context) {
	ginCPATraceState(c).confirmOffer()
}

// ConfirmGinCPAAuthStatement confirms the statement of a credential a route holds itself (a relay that selected it),
// immediately before the route writes that credential's upstream response.
func ConfirmGinCPAAuthStatement(c *gin.Context, statement AuthStatement) {
	ginCPATraceState(c).confirm(statement)
}

// GetGinCPAAuthStatement returns the credential statement confirmed for the current request.
func GetGinCPAAuthStatement(c *gin.Context) AuthStatement {
	if c == nil {
		return AuthStatement{}
	}
	value, exists := c.Get(ginCPATraceStateKey)
	if !exists {
		return AuthStatement{}
	}
	state, _ := value.(*cpaTraceState)
	return state.getConfirmed()
}

func (s *cpaTraceState) setProvimuxNegotiation(negotiated bool, requestID string) {
	if s == nil {
		return
	}
	s.mu.Lock()
	s.provimuxNegotiated = negotiated
	s.provimuxRequestID = strings.TrimSpace(requestID)
	s.mu.Unlock()
}

func (s *cpaTraceState) getProvimuxNegotiation() (bool, string) {
	if s == nil {
		return false, ""
	}
	s.mu.RLock()
	negotiated, requestID := s.provimuxNegotiated, s.provimuxRequestID
	s.mu.RUnlock()
	return negotiated, requestID
}

// SetGinProvimuxNegotiated records protocol-3 negotiation and the logical
// request UUID on the request's trace state before response headers commit.
func SetGinProvimuxNegotiated(c *gin.Context, requestID string) {
	ginCPATraceState(c).setProvimuxNegotiation(true, requestID)
}

// NoteGinProvimuxReceiptWritten records the request's confirmed statement once,
// after a protocol-3 negotiated HTTP response writes a non-empty receipt.
func NoteGinProvimuxReceiptWritten(c *gin.Context) {
	if c == nil {
		return
	}
	value, exists := c.Get(ginCPATraceStateKey)
	if !exists {
		return
	}
	state, _ := value.(*cpaTraceState)
	if state == nil {
		return
	}
	state.mu.Lock()
	if !state.provimuxNegotiated || state.provimuxReceiptNoted {
		state.mu.Unlock()
		return
	}
	state.provimuxReceiptNoted = true
	statement := state.confirmed
	state.mu.Unlock()
	ProvimuxNoteWritten(statement)
}

// applyAuthStatement writes the confirmed statement on the response headers.
func (w *cpaTraceResponseWriter) applyAuthStatement() {
	// One read: the kind, provider and host written here are one credential's confirmed statement, as sent on the
	// wire. Every pass sets or deletes all three, so a value put in the header map earlier (a staged status, a foreign
	// writer) never outlives the statement it belonged to.
	statement := w.state.getConfirmed().OnTheWire()
	for name, value := range map[string]string{CPAAuthKindHeader: statement.Kind, CPAAuthProviderHeader: statement.Provider, CPAAuthHostHeader: statement.Host} {
		if value != "" {
			w.ResponseWriter.Header().Set(name, value)
		} else {
			w.ResponseWriter.Header().Del(name)
		}
	}
	if negotiated, provimuxReqID := w.state.getProvimuxNegotiation(); negotiated {
		SetProvimuxNegotiatedHeaders(w.ResponseWriter.Header(), provimuxReqID)
		w.provimux.applied = AuthStatement{}
	} else {
		w.ResponseWriter.Header().Del(ProvimuxRequestIDHeader)
		SetProvimuxAnswerHeaders(w.ResponseWriter.Header(), statement) // Provimux: from the same statement (answered-by.md 5)
		w.provimux.applied = statement
	}
}
