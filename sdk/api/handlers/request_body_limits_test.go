package handlers

import (
	"bytes"
	"encoding/hex"
	"errors"
	"net/http"
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestReadRequestBodyDefaultDecompressionLimit(t *testing.T) {
	oversized := make([]byte, defaultMaxDecompressedRequestBodyBytes+1)

	t.Run("zstd exceeds fallback cap when maxBytes unset", func(t *testing.T) {
		compressed := zstdBody(t, oversized)
		if int64(len(compressed)) >= 1<<20 {
			t.Fatalf("expected highly compressible zstd payload, got %d bytes", len(compressed))
		}
		c, _ := newBodyRequest(t, compressed, "zstd")
		_, err := ReadRequestBody(c)
		var maxErr *http.MaxBytesError
		if !errors.As(err, &maxErr) || maxErr.Limit != defaultMaxDecompressedRequestBodyBytes {
			t.Fatalf("err = %v, want *http.MaxBytesError{Limit: %d}", err, defaultMaxDecompressedRequestBodyBytes)
		}
	})

	t.Run("gzip exceeds fallback cap when maxBytes unset", func(t *testing.T) {
		compressed := gzipBody(t, oversized)
		if int64(len(compressed)) >= 1<<20 {
			t.Fatalf("expected highly compressible gzip payload, got %d bytes", len(compressed))
		}
		c, _ := newBodyRequest(t, compressed, "gzip")
		_, err := ReadRequestBody(c)
		var maxErr *http.MaxBytesError
		if !errors.As(err, &maxErr) || maxErr.Limit != defaultMaxDecompressedRequestBodyBytes {
			t.Fatalf("err = %v, want *http.MaxBytesError{Limit: %d}", err, defaultMaxDecompressedRequestBodyBytes)
		}
	})
}

func TestReadRequestBodyZstdWindowCap(t *testing.T) {
	// Zstd frame declaring a 16 MiB sliding window (exceeds maxRequestBodyZstdWindowBytes = 8 MiB).
	window16MiB, err := hex.DecodeString("28b52ffd0470b900007b226d6f64656c223a226770742d362e312d736f6c227d2a82afeb")
	if err != nil {
		t.Fatal(err)
	}
	c, _ := newBodyRequest(t, window16MiB, "zstd")
	if _, err := ReadRequestBody(c); !errors.Is(err, zstd.ErrWindowSizeExceeded) {
		t.Fatalf("err = %v, want zstd.ErrWindowSizeExceeded", err)
	}
}

func TestReadRequestBodyContentEncodingDepthCap(t *testing.T) {
	plain := []byte(`{"model":"m","input":"hi"}`)
	twoLayer := zstdBody(t, gzipBody(t, plain))
	threeLayer := gzipBody(t, twoLayer)

	t.Run("two non-identity layers allowed even with identity tokens", func(t *testing.T) {
		c, _ := newBodyRequest(t, twoLayer, "identity, gzip, identity, zstd")
		decoded, err := ReadRequestBody(c)
		if err != nil {
			t.Fatalf("ReadRequestBody: %v", err)
		}
		if !bytes.Equal(decoded, plain) {
			t.Fatalf("decoded = %q, want %q", decoded, plain)
		}
	})

	t.Run("three comma-separated layers rejected", func(t *testing.T) {
		c, _ := newBodyRequest(t, threeLayer, "gzip, zstd, gzip")
		if _, err := ReadRequestBody(c); !errors.Is(err, errTooManyRequestContentEncodings) {
			t.Fatalf("err = %v, want errTooManyRequestContentEncodings", err)
		}
	})

	t.Run("three repeated Content-Encoding headers rejected", func(t *testing.T) {
		c, _ := newBodyRequest(t, threeLayer, "")
		c.Request.Header.Add("Content-Encoding", "gzip")
		c.Request.Header.Add("Content-Encoding", "zstd")
		c.Request.Header.Add("Content-Encoding", "gzip")
		if _, err := ReadRequestBody(c); !errors.Is(err, errTooManyRequestContentEncodings) {
			t.Fatalf("err = %v, want errTooManyRequestContentEncodings", err)
		}
	})

	t.Run("three layers rejected even when raw body is valid JSON", func(t *testing.T) {
		c, _ := newBodyRequest(t, plain, "gzip, gzip, gzip")
		if _, err := ReadRequestBody(c); !errors.Is(err, errTooManyRequestContentEncodings) {
			t.Fatalf("err = %v, want errTooManyRequestContentEncodings", err)
		}
	})
}
