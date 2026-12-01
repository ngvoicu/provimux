# SDK Advanced: Executors & Translators

This guide explains how to extend the embedded proxy with custom providers and schemas using the SDK. You will:
- Implement a provider executor that talks to your upstream API
- Register request/response translators for schema conversion
- Register models so they appear in `/v1/models`

The examples use the `/v8` module path and public packages only; [sdk-usage.md](sdk-usage.md) shows how to add the module (and how to get Provimux rather than upstream CLIProxyAPI).

## Concepts

- Provider executor: a runtime component implementing `auth.ProviderExecutor` (package `sdk/cliproxy/auth`) that performs outbound calls for a given provider key (e.g., `gemini`, `claude`, `codex`). Executors can also implement `auth.RequestPreparer` to inject credentials on raw HTTP requests.
- Translator registry: schema conversion functions routed by `sdk/translator`. The built‑in handlers translate between OpenAI/Gemini/Claude/Codex formats; you can register new ones.
- Model registry: publishes the list of available models per client/provider to power `/v1/models` and routing hints.

## 1) Implement a Provider Executor

Create a type that satisfies `auth.ProviderExecutor`: `Identifier`, `Execute`, `ExecuteStream`, `Refresh`, `CountTokens` and `HttpRequest`.

```go
package myprov

import (
	"context"
	"net/http"

	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
	clipexec "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

type Executor struct{}

func (Executor) Identifier() string { return "myprov" }

// Optional (coreauth.RequestPreparer): add credentials to raw HTTP requests.
func (Executor) PrepareRequest(req *http.Request, a *coreauth.Auth) error {
	if a != nil && a.Attributes["api_key"] != "" {
		req.Header.Set("Authorization", "Bearer "+a.Attributes["api_key"])
	}
	return nil
}

func (Executor) Execute(ctx context.Context, a *coreauth.Auth, req clipexec.Request, opts clipexec.Options) (clipexec.Response, error) {
	// req.Payload is already in the provider's format: call the upstream and return its JSON.
	return clipexec.Response{Payload: []byte(`{"ok":true}`)}, nil
}

func (Executor) ExecuteStream(ctx context.Context, a *coreauth.Auth, req clipexec.Request, opts clipexec.Options) (*clipexec.StreamResult, error) {
	ch := make(chan clipexec.StreamChunk, 1)
	go func() {
		defer close(ch)
		ch <- clipexec.StreamChunk{Payload: []byte("data: {\"done\":true}\n\n")}
	}()
	// Headers: the upstream's response headers, passed through to the client.
	return &clipexec.StreamResult{Headers: http.Header{}, Chunks: ch}, nil
}

func (Executor) Refresh(ctx context.Context, a *coreauth.Auth) (*coreauth.Auth, error) {
	return a, nil // nothing to refresh for a static key
}

func (Executor) CountTokens(ctx context.Context, a *coreauth.Auth, req clipexec.Request, opts clipexec.Options) (clipexec.Response, error) {
	return clipexec.Response{Payload: []byte(`{"total_tokens":0}`)}, nil
}

// HttpRequest adds the provider's credentials to req and sends it. The caller closes the body.
func (e Executor) HttpRequest(ctx context.Context, a *coreauth.Auth, req *http.Request) (*http.Response, error) {
	if err := e.PrepareRequest(req, a); err != nil {
		return nil, err
	}
	return http.DefaultClient.Do(req.WithContext(ctx))
}

var (
	_ coreauth.ProviderExecutor = Executor{}
	_ coreauth.RequestPreparer  = Executor{}
)
```

Register the executor with the core manager before starting the service:

```go
store := sdkauth.NewFileTokenStore() // sdkauth is sdk/auth
store.SetBaseDir(cfg.AuthDir)
core := coreauth.NewManager(store, nil, nil)
core.RegisterExecutor(myprov.Executor{})

svc, err := cliproxy.NewBuilder().WithConfig(cfg).WithConfigPath(cfgPath).WithCoreAuthManager(core).Build()
```

If your auth entries use provider `"myprov"`, the manager routes requests to your executor. The service registers its own executors only for the built‑in providers.

## 2) Register Translators

The handlers accept OpenAI/Gemini/Claude/Codex inputs. To support a new provider format, register translation functions in `sdk/translator`'s default registry.

Direction matters:
- Request: register from inbound schema to provider schema
- Response: register from provider schema back to inbound schema

Example: Convert OpenAI Chat → MyProv Chat and back.

```go
package myprov

import (
	"context"

	sdktr "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const FMyProv = sdktr.Format("myprov.chat")

func init() {
	sdktr.Register(sdktr.FormatOpenAI, FMyProv,
		// Request transform (model, rawJSON, stream). An error refuses the request before any upstream call.
		func(model string, raw []byte, stream bool) ([]byte, error) {
			return convertOpenAIToMyProv(model, raw, stream)
		},
		// Response transform (stream & non‑stream)
		sdktr.ResponseTransform{
			Stream: func(ctx context.Context, model string, originalReq, translatedReq, raw []byte, param *any) [][]byte {
				return convertStreamMyProvToOpenAI(model, originalReq, translatedReq, raw)
			},
			NonStream: func(ctx context.Context, model string, originalReq, translatedReq, raw []byte, param *any) []byte {
				return convertMyProvToOpenAI(model, originalReq, translatedReq, raw)
			},
		},
	)
}

// Your conversions.
func convertOpenAIToMyProv(model string, raw []byte, stream bool) ([]byte, error) { return raw, nil }
func convertStreamMyProvToOpenAI(model string, orig, tr, raw []byte) [][]byte     { return [][]byte{raw} }
func convertMyProvToOpenAI(model string, orig, tr, raw []byte) []byte             { return raw }
```

When the OpenAI handler receives a request that should route to `myprov`, the pipeline uses the registered transforms automatically. `ResponseTransform` also has `TokenCount`, for the answer of a token count.

## 3) Register Models

Expose models under `/v1/models` by registering them in the global model registry using the auth ID (client ID) and provider name.

```go
models := []*cliproxy.ModelInfo{
	{ID: "myprov-pro-1", Object: "model", Type: "myprov", DisplayName: "MyProv Pro 1"},
}
cliproxy.GlobalModelRegistry().RegisterClient(authID, "myprov", models)
```

The embedded server calls this automatically for built‑in providers; for custom providers, register during startup (e.g., after loading auths) or upon auth registration hooks.

## Credentials & Transports

- Use `Manager.SetRoundTripperProvider` to inject a per‑auth `http.RoundTripper` (e.g., a proxy). `Build` installs its default provider, so call it after `Build`:
  ```go
  core.SetRoundTripperProvider(myProvider) // returns a transport per auth, or nil for the default
  ```
- For raw HTTP flows, implement `PrepareRequest` and/or call `Manager.InjectCredentials(req, authID)` to set headers.

## Testing Tips

- Enable request logging: Management API GET/PUT `/v8/management/config/observability/logs/request-log` (or `/v0/management/request-log`)
- Toggle debug logs: Management API GET/PUT `/v8/management/config/observability/logs/debug` (or `/v0/management/debug`)
- Hot reload changes in `config.yaml` and the auth folder are picked up automatically by the watcher
