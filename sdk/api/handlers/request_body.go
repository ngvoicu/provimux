package handlers

import (
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"strings"

	"github.com/MoeForge/moego/json"
	"github.com/gin-gonic/gin"
	"github.com/klauspost/compress/zstd"
	log "github.com/sirupsen/logrus"
)

// MaxRequestBodyBytesContextKey stores the configured request body size limit (in bytes) on the Gin context.
const MaxRequestBodyBytesContextKey = "maxRequestBodyBytes"

// maxRequestBodyPreallocBytes caps initial buffer preallocation from Content-Length
// to prevent unbounded memory allocation from spoofed headers while covering typical
// multi-megabyte base64 payloads in a single allocation.
const maxRequestBodyPreallocBytes = 4 << 20

// defaultMaxDecompressedRequestBodyBytes bounds decompressed gzip/zstd request
// bodies when server.max-request-body-bytes is unset (<= 0), preventing small
// highly compressible payloads from expanding without bound.
const defaultMaxDecompressedRequestBodyBytes int64 = 64 << 20

// maxRequestBodyZstdWindowBytes bounds the zstd decoder sliding window to 8 MiB,
// matching the request-logging and plugin-auth decoders instead of the 512 MiB default.
const maxRequestBodyZstdWindowBytes = 8 << 20

// maxRequestContentEncodingLayers caps chained non-identity Content-Encoding layers.
const maxRequestContentEncodingLayers = 2

var errTooManyRequestContentEncodings = fmt.Errorf("too many request content encodings (max %d)", maxRequestContentEncodingLayers)

func effectiveMaxDecompressedRequestBodyBytes(maxBytes int64) int64 {
	if maxBytes <= 0 {
		return defaultMaxDecompressedRequestBodyBytes
	}
	return maxBytes
}

// ReadRawRequestBody reads the raw HTTP request body without Content-Encoding decoding,
// preallocating from Content-Length when available to avoid io.ReadAll slice-doubling copies.
func ReadRawRequestBody(c *gin.Context) ([]byte, error) {
	if c == nil || c.Request == nil || c.Request.Body == nil {
		return nil, errors.New("cannot read nil body")
	}
	maxBytes := c.GetInt64(MaxRequestBodyBytesContextKey)
	return readAllWithContentLengthHint(c.Request.Body, c.Request.ContentLength, maxBytes)
}

func readAllWithContentLengthHint(r io.Reader, contentLength, maxBytes int64) ([]byte, error) {
	if contentLength <= 0 {
		return io.ReadAll(r)
	}
	prealloc := contentLength
	if maxBytes > 0 && prealloc > maxBytes {
		prealloc = maxBytes
	}
	if prealloc > maxRequestBodyPreallocBytes {
		prealloc = maxRequestBodyPreallocBytes
	}
	// Allocate one extra byte so an exact Content-Length body hits EOF without triggering slice growth.
	buf := make([]byte, 0, int(prealloc)+1)
	for {
		if len(buf) == cap(buf) {
			buf = append(buf, 0)[:len(buf)]
		}
		n, err := r.Read(buf[len(buf):cap(buf)])
		buf = buf[:len(buf)+n]
		if err != nil {
			if err == io.EOF {
				err = nil
			}
			return buf, err
		}
	}
}

// ReadRequestBody reads the incoming request body and decodes supported
// Content-Encoding values before handlers inspect JSON fields.
func ReadRequestBody(c *gin.Context) ([]byte, error) {
	maxBytes := int64(0)
	if c != nil {
		maxBytes = c.GetInt64(MaxRequestBodyBytesContextKey)
	}
	raw, err := ReadRawRequestBody(c)
	if err != nil {
		return nil, err
	}

	encoding := ""
	if c != nil && c.Request != nil {
		encoding = strings.TrimSpace(strings.Join(c.Request.Header.Values("Content-Encoding"), ","))
	}
	if encoding == "" || strings.EqualFold(encoding, "identity") {
		return raw, nil
	}

	decoded, err := decodeRequestBody(raw, encoding, maxBytes)
	if err != nil {
		var maxBytesErr *http.MaxBytesError
		if errors.As(err, &maxBytesErr) || errors.Is(err, errTooManyRequestContentEncodings) {
			return nil, err
		}
		if json.Valid(raw) {
			return raw, nil
		}
		return nil, err
	}
	// The body is now plaintext: drop Content-Encoding so nothing downstream
	// (executors, plugins, header passthrough) decodes or forwards it again.
	c.Request.Header.Del("Content-Encoding")
	return decoded, nil
}

func decodeRequestBody(raw []byte, encoding string, maxBytes int64) ([]byte, error) {
	parts := strings.Split(encoding, ",")
	layers := 0
	for _, part := range parts {
		enc := strings.ToLower(strings.TrimSpace(part))
		if enc == "" || enc == "identity" {
			continue
		}
		layers++
		if layers > maxRequestContentEncodingLayers {
			return nil, errTooManyRequestContentEncodings
		}
	}
	limit := effectiveMaxDecompressedRequestBodyBytes(maxBytes)
	body := raw
	for i := len(parts) - 1; i >= 0; i-- {
		enc := strings.ToLower(strings.TrimSpace(parts[i]))
		switch enc {
		case "", "identity":
			continue
		case "zstd":
			decoded, err := decodeZstdRequestBody(body, limit)
			if err != nil {
				return nil, err
			}
			body = decoded
		case "gzip", "x-gzip":
			decoded, err := decodeGzipRequestBody(body, limit)
			if err != nil {
				return nil, err
			}
			body = decoded
		default:
			return nil, fmt.Errorf("unsupported request content encoding: %s", enc)
		}
	}
	return body, nil
}

func decodeGzipRequestBody(raw []byte, maxBytes int64) ([]byte, error) {
	maxBytes = effectiveMaxDecompressedRequestBodyBytes(maxBytes)
	gzReader, errNewReader := gzip.NewReader(bytes.NewReader(raw))
	if errNewReader != nil {
		return nil, fmt.Errorf("failed to create gzip request decoder: %w", errNewReader)
	}
	defer func() {
		if errClose := gzReader.Close(); errClose != nil {
			log.Warnf("failed to close gzip request decoder: %v", errClose)
		}
	}()

	var reader io.Reader = gzReader
	if maxBytes > 0 && maxBytes < math.MaxInt64 {
		reader = io.LimitReader(gzReader, maxBytes+1)
	}
	decoded, errReadAll := io.ReadAll(reader)
	if errReadAll != nil {
		return nil, fmt.Errorf("failed to decode gzip request body: %w", errReadAll)
	}
	if maxBytes > 0 && int64(len(decoded)) > maxBytes {
		return nil, &http.MaxBytesError{Limit: maxBytes}
	}
	return decoded, nil
}

func decodeZstdRequestBody(raw []byte, maxBytes int64) ([]byte, error) {
	maxBytes = effectiveMaxDecompressedRequestBodyBytes(maxBytes)
	decoder, err := zstd.NewReader(
		bytes.NewReader(raw),
		zstd.WithDecoderConcurrency(1),
		zstd.WithDecoderLowmem(true),
		zstd.WithDecoderMaxWindow(maxRequestBodyZstdWindowBytes),
	)
	if err != nil {
		return nil, fmt.Errorf("failed to create zstd request decoder: %w", err)
	}
	defer decoder.Close()

	var reader io.Reader = decoder
	if maxBytes > 0 && maxBytes < math.MaxInt64 {
		reader = io.LimitReader(decoder, maxBytes+1)
	}
	decoded, err := io.ReadAll(reader)
	if err != nil {
		return nil, fmt.Errorf("failed to decode zstd request body: %w", err)
	}
	if maxBytes > 0 && int64(len(decoded)) > maxBytes {
		return nil, &http.MaxBytesError{Limit: maxBytes}
	}
	return decoded, nil
}
