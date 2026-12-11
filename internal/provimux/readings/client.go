package readings

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"
)

const (
	siteURL       = "https://providers.dev/api/v2"
	assetTimeout  = 30 * time.Second
	maxAssetBytes = 8 << 20 // Largest shard at the site pin is under 2 MiB.
	maxClockSkew  = 24 * time.Hour

	// Failure categories matching the closed set reported by management status endpoints.
	FailureHTTP     = "http_status"
	FailureResponse = "invalid_response"
	FailureNetwork  = "network"
)

// FetchError classifies a failed catalog refresh without leaking response bodies.
type FetchError struct {
	Category string
	Status   int
	Err      error
}

func (e *FetchError) Error() string {
	if e == nil {
		return ""
	}
	if e.Err != nil {
		return e.Err.Error()
	}
	if e.Category == FailureHTTP {
		return fmt.Sprintf("HTTP %d", e.Status)
	}
	return e.Category
}

func (e *FetchError) Unwrap() error { return e.Err }

func responseError(err error) error {
	if err == nil {
		return nil
	}
	var fe *FetchError
	if errors.As(err, &fe) {
		return err
	}
	return &FetchError{Category: FailureResponse, Err: err}
}

var errSkew = errors.New("readings snapshot mismatch")

// This is the union of the stock gateway's attribution and listing providers.
// Keeping it independent of credentials makes every installation request the same shards.
var defaultProviders = [...]string{
	"anthropic", "antigravity", "cerebras", "claude-subscription", "deepseek", "devin", "fireworks-ai",
	"github-copilot", "google", "google-vertex", "groq", "kimi-code-plan-global", "meta-subscription",
	"mistral", "moonshotai", "openai", "openai-codex", "openrouter", "togetherai", "xai",
}

type Options struct {
	// CacheRoot is the writable parent of readings/. An empty root disables persistence.
	CacheRoot string
	// Transport optionally supplies a catalog proxy or an offline test transport.
	Transport http.RoundTripper
	// Providers overrides the gateway's fixed provider set when non-nil.
	Providers []string
	// Now is the clock for refresh and cache validation. It defaults to time.Now.
	Now func() time.Time
	// Commit optionally fences publication and durable writes against a service generation.
	Commit func(func()) bool
	// UserAgent optionally sets the User-Agent header sent on catalog requests.
	UserAgent string
	// AssetTimeout optionally overrides the per-asset request deadline (defaults to 30s).
	AssetTimeout time.Duration
}

type refresh struct {
	done chan struct{}
	err  error
}

// Client owns a single in-memory snapshot and serializes refreshes. Use a
// service-owned context to control the shared work.
type Client struct {
	http         *http.Client
	now          func() time.Time
	wanted       map[string]bool
	path         string
	cacheErr     error
	commit       func(func()) bool
	userAgent    string
	assetTimeout time.Duration
	held         atomic.Pointer[Catalog]

	stateMu   sync.Mutex
	fromCache bool
	fetchedAt time.Time

	mu      sync.Mutex
	running *refresh
	file    cacheFile // accessed only by the active refresh after construction
}

// NewClient loads the complete disk snapshot, when available. A missing or
// invalid cache leaves a cold client that can still refresh.
func NewClient(options Options) (*Client, error) {
	httpClient := &http.Client{
		Transport: options.Transport,
		// The catalog uses fixed endpoints. Keep all requests on that origin
		// and path even if a response includes a Location header.
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	timeout := options.AssetTimeout
	if timeout <= 0 {
		timeout = assetTimeout
	}
	c := &Client{
		http:         httpClient,
		now:          options.Now,
		wanted:       map[string]bool{},
		commit:       options.Commit,
		userAgent:    strings.TrimSpace(options.UserAgent),
		assetTimeout: timeout,
	}
	if c.now == nil {
		c.now = time.Now
	}
	providers := options.Providers
	if providers == nil {
		providers = defaultProviders[:]
	}
	for _, id := range providers {
		if !validProvider(id) {
			return nil, fmt.Errorf("invalid provider ID %q", id)
		}
		c.wanted[id] = true
	}
	path, file, err := openCache(options.CacheRoot)
	c.path = path
	if err == nil && file.Format != 0 {
		var catalog *Catalog
		catalog, err = file.catalog(c.wanted, c.now())
		if err == nil {
			c.file = file
			c.held.Store(catalog)
			c.fromCache = true
			if t, errParse := time.Parse(time.RFC3339Nano, string(file.CheckedAt)); errParse == nil {
				c.fetchedAt = t.UTC()
			}
		}
	}
	c.cacheErr = err
	return c, nil
}

// CacheLoadError reports a startup cache failure. A missing file is normal.
func (c *Client) CacheLoadError() error { return c.cacheErr }

func (c *Client) Held() *Catalog { return c.held.Load() }

// State reports whether the currently held catalog was loaded from the disk
// cache without a live confirmation yet, and when it arrived.
func (c *Client) State() (fromCache bool, fetchedAt time.Time) {
	if c == nil {
		return false, time.Time{}
	}
	c.stateMu.Lock()
	defer c.stateMu.Unlock()
	return c.fromCache, c.fetchedAt
}

// Refresh conditionally loads the full provider set. It retries the whole
// round once without validators if meta and a provider disagree.
func (c *Client) Refresh(ctx context.Context) error {
	c.mu.Lock()
	if current := c.running; current != nil {
		c.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-current.done:
			return current.err
		}
	}
	current := &refresh{done: make(chan struct{})}
	c.running = current
	c.mu.Unlock()

	file, catalog, allReused, err := c.round(ctx, c.file)
	if errors.Is(err, errSkew) {
		file, catalog, allReused, err = c.round(ctx, cacheFile{})
	}
	if err == nil {
		err = ctx.Err()
	}
	if err == nil {
		checkedAt, errParse := time.Parse(time.RFC3339Nano, string(file.CheckedAt))
		if errParse != nil {
			checkedAt = c.now().UTC()
		}
		publish := func() {
			c.file = file
			c.held.Store(catalog)
			c.stateMu.Lock()
			c.fromCache = false
			if !allReused || c.fetchedAt.IsZero() {
				c.fetchedAt = checkedAt.UTC()
			}
			c.stateMu.Unlock()
			if c.path != "" {
				if writeErr := file.write(c.path); writeErr != nil {
					err = fmt.Errorf("persist readings: %w", writeErr)
				}
			}
		}
		switch {
		case c.commit == nil:
			publish()
		case !c.commit(publish):
			err = context.Canceled
		}
	}

	c.mu.Lock()
	current.err = err
	close(current.done)
	c.running = nil
	c.mu.Unlock()
	return err
}

func (c *Client) round(ctx context.Context, prior cacheFile) (cacheFile, *Catalog, bool, error) {
	now := c.now().UTC()
	file := cacheFile{
		Format: 1, Exact: true, CheckedAt: Instant(now.Format(time.RFC3339Nano)), Providers: map[string]asset{},
	}
	priorMeta := prior.Meta
	if !prior.Exact {
		priorMeta.ETag = nil
	}
	metaAsset, reused, err := c.fetch(ctx, "/meta", priorMeta)
	if err != nil {
		return cacheFile{}, nil, false, err
	}
	file.Meta = metaAsset
	meta, err := decodeMeta(metaAsset.Body, now)
	if err != nil {
		return cacheFile{}, nil, false, responseError(err)
	}
	if held := c.Held(); held != nil {
		switch strings.Compare(meta.GeneratedAt.key(), held.snapshot.GeneratedAt.key()) {
		case -1:
			return cacheFile{}, nil, false, responseError(fmt.Errorf("older readings snapshot"))
		case 0:
			if meta.DatasetVersion != held.snapshot.DatasetVersion {
				return cacheFile{}, nil, false, responseError(fmt.Errorf("conflicting readings datasets at the same instant"))
			}
		}
	}

	providers := selectProviders(meta.Directory, c.wanted)
	allReused := reused
	candidate := newCatalog(meta.Snapshot)
	for _, id := range providers {
		priorProvider := prior.Providers[id]
		if !prior.Exact {
			priorProvider.ETag = nil
		}
		providerAsset, reused, err := c.fetch(ctx, "/readings/"+id, priorProvider)
		if err != nil {
			return cacheFile{}, nil, false, err
		}
		file.Providers[id] = providerAsset
		allReused = allReused && reused
		if err := addAsset(candidate, id, providerAsset.Body); err != nil {
			return cacheFile{}, nil, false, responseError(err)
		}
	}
	if allReused {
		return file, c.Held(), true, nil
	}
	candidate.keepRaw(file.Meta, file.Providers, providers, true)
	return file, candidate, false, nil
}

func decodeMeta(body []byte, now time.Time) (Meta, error) {
	if len(body) > maxAssetBytes {
		return Meta{}, fmt.Errorf("oversized meta")
	}
	meta, err := decode[Meta](body)
	if err != nil {
		return Meta{}, fmt.Errorf("decode meta: %w", err)
	}
	if _, ok := meta.GeneratedAt.calendar(); meta.ContractVersion != 2 || !ok {
		return Meta{}, fmt.Errorf("invalid meta snapshot")
	}
	if meta.GeneratedAt.key() > Instant(now.UTC().Add(maxClockSkew).Format(time.RFC3339Nano)).key() {
		return Meta{}, fmt.Errorf("future readings snapshot")
	}
	known := map[string]bool{}
	for _, id := range meta.Directory.Providers {
		if !validProvider(id) || known[id] {
			return Meta{}, fmt.Errorf("invalid or duplicate directory provider %q", id)
		}
		known[id] = true
	}
	for _, route := range meta.Directory.PIRoutes {
		for _, ids := range [][]string{route.APIKey, route.Login} {
			for _, id := range ids {
				if !known[id] {
					return Meta{}, fmt.Errorf("unknown PI route provider %q", id)
				}
			}
		}
	}
	return meta, nil
}

func selectProviders(directory Directory, wanted map[string]bool) []string {
	var ids []string
	for _, id := range directory.Providers {
		if wanted[id] {
			ids = append(ids, id)
		}
	}
	slices.Sort(ids)
	return ids
}

func addAsset(candidate *Catalog, id string, body []byte) error {
	if len(body) > maxAssetBytes {
		return fmt.Errorf("%s: oversized provider asset", id)
	}
	envelope, err := decode[One[ProviderReadings]](body)
	if err != nil {
		return fmt.Errorf("%s: %w", id, err)
	}
	snapshot := candidate.snapshot
	if _, ok := envelope.Meta.GeneratedAt.calendar(); !ok ||
		envelope.Meta.ContractVersion != snapshot.ContractVersion ||
		envelope.Meta.DatasetVersion != snapshot.DatasetVersion ||
		envelope.Meta.GeneratedAt.key() != snapshot.GeneratedAt.key() {
		return fmt.Errorf("%s: %w", id, errSkew)
	}
	if err := candidate.addProvider(id, envelope.Data); err != nil {
		return fmt.Errorf("%s: %w", id, err)
	}
	return nil
}

func (c *Client) fetch(ctx context.Context, path string, prior asset) (asset, bool, error) {
	tag := validator(prior.ETag)
	fetched, unchanged, err := c.request(ctx, path, tag)
	if err != nil || !unchanged {
		return fetched, false, err
	}
	if tag != "" && len(prior.Body) > 0 {
		return prior, true, nil
	}
	fetched, unchanged, err = c.request(ctx, path, "")
	if err == nil && unchanged {
		err = responseError(fmt.Errorf("%s: HTTP 304 without a validated body", path))
	}
	return fetched, false, err
}

func (c *Client) request(ctx context.Context, path, etag string) (asset, bool, error) {
	ctx, cancel := context.WithTimeout(ctx, c.assetTimeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, siteURL+path, nil)
	if err != nil {
		return asset{}, false, &FetchError{Category: FailureNetwork, Err: err}
	}
	req.Header.Set("Accept", "application/json")
	if c.userAgent != "" {
		req.Header.Set("User-Agent", c.userAgent)
	}
	if etag != "" {
		req.Header.Set("If-None-Match", etag)
	}
	res, err := c.http.Do(req)
	if err != nil {
		return asset{}, false, &FetchError{Category: FailureNetwork, Err: fmt.Errorf("%s: %w", path, err)}
	}
	defer res.Body.Close()
	switch res.StatusCode {
	case http.StatusNotModified:
		return asset{}, true, nil
	case http.StatusOK:
		body, err := readBounded(res.Body, maxAssetBytes)
		if err != nil {
			category := FailureNetwork
			if errors.Is(err, errOversized) {
				category = FailureResponse
			}
			return asset{}, false, &FetchError{Category: category, Err: fmt.Errorf("%s: %w", path, err)}
		}
		tag := res.Header.Get("ETag")
		var value *string
		if validator(&tag) != "" {
			value = &tag
		}
		return asset{ETag: value, Body: body}, false, nil
	default:
		return asset{}, false, &FetchError{Category: FailureHTTP, Status: res.StatusCode, Err: fmt.Errorf("%s: HTTP %d", path, res.StatusCode)}
	}
}

func validator(tag *string) string {
	if tag == nil {
		return ""
	}
	opaque := strings.TrimPrefix(*tag, "W/")
	if len(opaque) < 2 || opaque[0] != '"' || opaque[len(opaque)-1] != '"' {
		return ""
	}
	if !utf8.ValidString(opaque) {
		return ""
	}
	for _, b := range []byte(opaque[1 : len(opaque)-1]) {
		if b < 0x21 || b == '"' || b == 0x7f {
			return ""
		}
	}
	return *tag
}
