package auth

import (
	"bytes"
	"compress/flate"
	"compress/gzip"
	"compress/zlib"
	"context"
	"io"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/andybalholm/brotli"
	"github.com/klauspost/compress/zstd"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/httptransport"
)

// provimuxObservation is what one try's HTTP exchanges brought back, as the transport saw them.
type provimuxObservation struct {
	mu        sync.Mutex
	exchanges []*provimuxExchange
}

type provimuxExchange struct {
	mu          sync.Mutex
	scheme      string
	host        string
	port        string
	shouldRetry string
	failed      bool // no response arrived
	status      int
	length      int64 // Content-Length; -1 unknown
	encoding    string
	retryAfter  string
	body        bytes.Buffer
	read        int64
	eof         bool
	tooLarge    bool
}

type provimuxResponse struct {
	status             int
	body               []byte
	retryAfter         string
	shouldRetry        string
	scheme, host, port string
}

// refusal returns the try's last response when every exchange of the try got a complete error response (nothing
// failed without one, nothing had a non-error status, every body was read to its end), with its body decoded.
func (o *provimuxObservation) refusal() (provimuxResponse, bool) {
	o.mu.Lock()
	exchanges := append([]*provimuxExchange(nil), o.exchanges...)
	o.mu.Unlock()
	if len(exchanges) == 0 {
		return provimuxResponse{}, false
	}
	for _, exchange := range exchanges {
		exchange.mu.Lock()
		complete := !exchange.failed && exchange.status >= 400 && !exchange.tooLarge &&
			(exchange.eof || (exchange.length >= 0 && exchange.read == exchange.length))
		exchange.mu.Unlock()
		if !complete {
			return provimuxResponse{}, false
		}
	}
	last := exchanges[len(exchanges)-1]
	last.mu.Lock()
	defer last.mu.Unlock()
	body, ok := provimuxDecode(last.body.Bytes(), last.encoding)
	if !ok {
		return provimuxResponse{}, false
	}
	return provimuxResponse{status: last.status, body: body, retryAfter: last.retryAfter, shouldRetry: last.shouldRetry,
		scheme: last.scheme, host: last.host, port: last.port}, true
}

// provimuxObserve returns ctx with a transport decorator that notes each HTTP exchange of the try on observed. It
// changes no byte: a response with a non-error status is handed back as it came, an error response's body is read
// through a tap that keeps a copy of at most provimuxObservedBodyMax bytes. A decorator ctx already carried still runs,
// inside this one.
func provimuxObserve(ctx context.Context, observed *provimuxObservation) context.Context {
	outer := ctx
	return httptransport.WithDecorator(ctx, func(next http.RoundTripper) http.RoundTripper {
		inner := next
		if decorated := httptransport.Decorate(outer, &http.Client{Transport: next}); decorated != nil && decorated.Transport != nil {
			inner = decorated.Transport
		}
		return &provimuxObserver{next: inner, observed: observed}
	})
}

type provimuxObserver struct {
	next     http.RoundTripper
	observed *provimuxObservation
}

func (o *provimuxObserver) RoundTrip(req *http.Request) (*http.Response, error) {
	exchange := &provimuxExchange{length: -1}
	if req.URL != nil {
		exchange.scheme, exchange.host, exchange.port = strings.ToLower(req.URL.Scheme), req.URL.Hostname(), req.URL.Port()
	}
	o.observed.mu.Lock()
	o.observed.exchanges = append(o.observed.exchanges, exchange)
	o.observed.mu.Unlock()
	resp, err := o.next.RoundTrip(req)
	exchange.mu.Lock()
	defer exchange.mu.Unlock()
	if err != nil || resp == nil {
		exchange.failed = true
		return resp, err
	}
	exchange.status = resp.StatusCode
	if resp.StatusCode < 400 || resp.Body == nil {
		return resp, nil
	}
	exchange.length = resp.ContentLength
	if !resp.Uncompressed {
		exchange.encoding = resp.Header.Get("Content-Encoding")
	}
	exchange.retryAfter = resp.Header.Get("Retry-After")
	exchange.shouldRetry = resp.Header.Get("X-Should-Retry")
	resp.Body = &provimuxBodyTap{ReadCloser: resp.Body, exchange: exchange}
	return resp, nil
}

// provimuxBodyTap hands an error body on unchanged and keeps a copy of it.
type provimuxBodyTap struct {
	io.ReadCloser
	exchange *provimuxExchange
}

func (t *provimuxBodyTap) Read(p []byte) (int, error) {
	n, err := t.ReadCloser.Read(p)
	t.exchange.mu.Lock()
	t.exchange.read += int64(n)
	if t.exchange.body.Len()+n <= provimuxObservedBodyMax {
		t.exchange.body.Write(p[:n])
	} else {
		t.exchange.tooLarge = true
	}
	if err == io.EOF {
		t.exchange.eof = true
	}
	t.exchange.mu.Unlock()
	return n, err
}

// provimuxDecode undoes the Content-Encoding of a kept error body (gzip, deflate, br, zstd, in the header's order), or
// a gzip or zstd body sent without the header (as upstream's executors detect it). The result is at most four times
// provimuxObservedBodyMax.
func provimuxDecode(body []byte, encoding string) ([]byte, bool) {
	encodings := strings.Split(strings.ToLower(encoding), ",")
	if strings.TrimSpace(encoding) == "" {
		switch {
		case bytes.HasPrefix(body, []byte{0x1f, 0x8b}):
			encodings = []string{"gzip"}
		case bytes.HasPrefix(body, []byte{0x28, 0xb5, 0x2f, 0xfd}):
			encodings = []string{"zstd"}
		default:
			return body, true
		}
	}
	for i := len(encodings) - 1; i >= 0; i-- {
		var reader io.Reader
		var errReader error
		source := bytes.NewReader(body)
		switch strings.TrimSpace(encodings[i]) {
		case "", "identity":
			continue
		case "gzip", "x-gzip":
			reader, errReader = gzip.NewReader(source)
		case "deflate":
			var zr io.ReadCloser
			if zr, errReader = zlib.NewReader(source); errReader != nil {
				reader, errReader = flate.NewReader(bytes.NewReader(body)), nil
			} else {
				reader = zr
			}
		case "br":
			reader = brotli.NewReader(source)
		case "zstd":
			decoder, errZstd := zstd.NewReader(source)
			if errZstd != nil {
				return nil, false
			}
			defer decoder.Close()
			reader = decoder
		default:
			return nil, false
		}
		if errReader != nil {
			return nil, false
		}
		decoded, errRead := io.ReadAll(io.LimitReader(reader, 4*provimuxObservedBodyMax+1))
		if errRead != nil || len(decoded) > 4*provimuxObservedBodyMax {
			return nil, false
		}
		body = decoded
	}
	return body, true
}

// provimuxStatusText names a failure for the log: its status, or that no answer came.
func provimuxStatusText(err error) string {
	if status := statusCodeFromError(err); status != 0 {
		return "status " + strconv.Itoa(status)
	}
	return "no answer"
}

func provimuxAuthProvider(auth *Auth) string {
	if auth == nil {
		return ""
	}
	return strings.ToLower(strings.TrimSpace(auth.Provider))
}

// provimuxParseRetryAfter parses a Retry-After value (RFC 9110 10.2.3): a whole number of seconds, or an HTTP date
// (relative to now; a past date is 0).
func provimuxParseRetryAfter(raw string, now time.Time) (time.Duration, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, false
	}
	if seconds, err := strconv.ParseUint(raw, 10, 32); err == nil {
		return time.Duration(seconds) * time.Second, true
	}
	if at, err := http.ParseTime(raw); err == nil {
		return max(at.Sub(now), 0), true
	}
	return 0, false
}
