# CLI Proxy SDK Guide

The `sdk/cliproxy` package exposes the proxy as a reusable Go library so external programs can embed the routing, authentication, hot‑reload, and translation layers without depending on the CLI binary.

An external module can import only the public packages under `sdk/`: Go refuses an import of `internal/...` from another module. Everything below uses public packages only.

## Install & Import

The module path is `github.com/router-for-me/CLIProxyAPI/v8` (note `/v8`). That path alone gives you upstream CLIProxyAPI. To embed Provimux, keep the path and replace it with Provimux's module, at a Provimux release built on the same CLIProxyAPI version:

```bash
go mod init example.com/embed
go mod edit -replace github.com/router-for-me/CLIProxyAPI/v8=github.com/ngvoicu/provimux/v8@v8.1.8-pmx.2
go get github.com/router-for-me/CLIProxyAPI/v8@v8.1.8
go mod tidy
```

`v8.1.8-pmx.2` is a Provimux release tag ([Releases](https://github.com/ngvoicu/provimux/releases)), and `v8.1.8` the CLIProxyAPI version it is built on. A `replace` applies only in your main module: a library that embeds Provimux has to ask its users to add the same line.

```go
import (
    "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy"
    "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)
```

## Minimal Embed

```go
package main

import (
	"context"
	"errors"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)

func main() {
	cfg, err := config.LoadConfig("config.yaml")
	if err != nil {
		panic(err)
	}

	svc, err := cliproxy.NewBuilder().
		WithConfig(cfg).
		WithConfigPath("config.yaml"). // absolute or working-dir relative
		Build()
	if err != nil {
		panic(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	if err := svc.Run(ctx); err != nil && !errors.Is(err, context.Canceled) {
		panic(err)
	}
}
```

The service manages config/auth watching, background token refresh, and graceful shutdown. Cancel the context to stop it. The config is the same file the binary reads: start from `config.example.yaml`, and set at least one client key under `access.api-keys` (with Provimux an empty list refuses every request).

## Server Options (middleware, routes, logs)

The options live in `sdk/api` (`api.ServerOption`), and the builder takes them with `WithServerOptions`:

```go
import (
	"path/filepath"

	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/api/handlers"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/logging"
)

svc, err := cliproxy.NewBuilder().
	WithConfig(cfg).
	WithConfigPath("config.yaml").
	WithServerOptions(
		// Add global middleware
		api.WithMiddleware(func(c *gin.Context) { c.Header("X-Embed", "1"); c.Next() }),
		// Tweak the gin engine early (CORS, trusted proxies, etc.)
		api.WithEngineConfigurator(func(e *gin.Engine) { e.ForwardedByClientIP = true }),
		// Add your own routes after the defaults
		api.WithRouterConfigurator(func(e *gin.Engine, _ *handlers.BaseAPIHandler, _ *config.Config) {
			e.GET("/healthz", func(c *gin.Context) { c.String(200, "ok") })
		}),
		// Override the request log writer and folder
		api.WithRequestLoggerFactory(func(cfg *config.Config, cfgPath string) logging.RequestLogger {
			return logging.NewFileRequestLogger(true, "logs", filepath.Dir(cfgPath))
		}),
	).
	Build()
```

These options mirror the internals used by the CLI server. `sdk/api` also has `WithLocalManagementPassword` and `WithKeepAliveEndpoint`.

## Management API (when embedded)

- Management endpoints are mounted only when `management.secret-key` is set in `config.yaml`; every request needs that key.
- By default they answer only requests from the same machine. Remote access additionally requires `management.allow-remote: true`.
- [management-api-v8.md](management-api-v8.md) lists the endpoints. Your embedded server exposes them under `/v8/management` (and the older `/v0/management`) on the configured port.

## Using the Core Auth Manager

The service uses a core `auth.Manager` (package `sdk/cliproxy/auth`) for selection, execution, and auto‑refresh. When embedding, you can provide your own manager, for example to register executors of your own ([sdk-advanced.md](sdk-advanced.md)):

```go
import (
	sdkauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

store := sdkauth.NewFileTokenStore() // the store the service uses by default
store.SetBaseDir(cfg.AuthDir)
core := coreauth.NewManager(store, nil, nil) // nil selector: round robin

svc, err := cliproxy.NewBuilder().
	WithConfig(cfg).
	WithConfigPath("config.yaml").
	WithCoreAuthManager(core).
	Build()
```

`Build` sets the manager's per‑auth transport provider to its default. To use your own, set it after `Build`:

```go
type myRTProvider struct{}

func (myRTProvider) RoundTripperFor(a *coreauth.Auth) http.RoundTripper {
	if a == nil || a.ProxyURL == "" {
		return nil // nil: the default transport
	}
	u, err := url.Parse(a.ProxyURL)
	if err != nil {
		return nil
	}
	return &http.Transport{Proxy: http.ProxyURL(u)}
}

core.SetRoundTripperProvider(myRTProvider{})
```

Programmatic execution is available on the manager (`clipexec` is `sdk/cliproxy/executor`):

```go
// Non‑streaming
resp, err := core.Execute(ctx, []string{"gemini"}, req, opts) // req clipexec.Request, opts clipexec.Options

// Streaming: a *clipexec.StreamResult with the upstream headers and a channel of chunks
stream, err := core.ExecuteStream(ctx, []string{"gemini"}, req, opts)
if err == nil {
	for chunk := range stream.Chunks {
		if chunk.Err != nil { /* the stream ended with an error */ }
		_ = chunk.Payload
	}
}
```

Note: Built‑in provider executors are wired automatically when you run the `Service`. If you want to use `Manager` stand‑alone without the HTTP server, you must register your own executors that implement `auth.ProviderExecutor`.

## Custom Client Sources

Replace the default loaders if your creds live outside the local filesystem:

```go
type memoryTokenProvider struct{}

func (p *memoryTokenProvider) Load(ctx context.Context, cfg *config.Config) (*cliproxy.TokenClientResult, error) {
	// Populate from memory/remote store and return counts
	return &cliproxy.TokenClientResult{}, nil
}

svc, err := cliproxy.NewBuilder().
	WithConfig(cfg).
	WithConfigPath("config.yaml").
	WithTokenClientProvider(&memoryTokenProvider{}).
	WithAPIKeyClientProvider(cliproxy.NewAPIKeyClientProvider()).
	Build()
```

## Hooks

Observe lifecycle without patching internals:

```go
hooks := cliproxy.Hooks{
	OnBeforeStart: func(cfg *config.Config) { log.Infof("starting on :%d", cfg.Port) },
	OnAfterStart:  func(s *cliproxy.Service) { log.Info("ready") },
	// Also: OnConfigApplied func(*cliproxy.Service, *config.Config), after each config reload.
}
svc, err := cliproxy.NewBuilder().WithConfig(cfg).WithConfigPath("config.yaml").WithHooks(hooks).Build()
```

## Shutdown

`Run` defers `Shutdown`, so cancelling the parent context is enough. To stop manually:

```go
ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
defer cancel()
_ = svc.Shutdown(ctx)
```

## Notes

- Hot reload: changes to `config.yaml` and to the auth folder are picked up automatically.
- Request logging can be toggled at runtime via the Management API.
- The examples on this page and in [sdk-advanced.md](sdk-advanced.md) and [sdk-access.md](sdk-access.md) compile together in one external module against the release named above.
