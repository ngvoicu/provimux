# SDK 高级指南：执行器与翻译器

本文介绍如何使用 SDK 扩展内嵌代理：
- 实现自定义 Provider 执行器以调用你的上游 API
- 注册请求/响应翻译器进行协议转换
- 注册模型以出现在 `/v1/models`

示例使用 `/v8` 模块路径，且只使用公开包；如何添加模块（以及如何获得 Provimux 而不是上游 CLIProxyAPI）见 [sdk-usage_CN.md](sdk-usage_CN.md)。

## 概念

- Provider 执行器：实现 `auth.ProviderExecutor`（包 `sdk/cliproxy/auth`）的运行时组件，负责某个 provider key（如 `gemini`、`claude`、`codex`）的真正出站调用。若实现 `auth.RequestPreparer` 接口，可在原始 HTTP 请求上注入凭据。
- 翻译器注册表：由 `sdk/translator` 驱动的协议转换函数。内置了 OpenAI/Gemini/Claude/Codex 的互转；你也可以注册新的格式转换。
- 模型注册表：对外发布可用模型列表，供 `/v1/models` 与路由参考。

## 1) 实现 Provider 执行器

创建类型满足 `auth.ProviderExecutor` 接口：`Identifier`、`Execute`、`ExecuteStream`、`Refresh`、`CountTokens` 与 `HttpRequest`。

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

// 可选（coreauth.RequestPreparer）：在原始 HTTP 请求上注入凭据。
func (Executor) PrepareRequest(req *http.Request, a *coreauth.Auth) error {
	if a != nil && a.Attributes["api_key"] != "" {
		req.Header.Set("Authorization", "Bearer "+a.Attributes["api_key"])
	}
	return nil
}

func (Executor) Execute(ctx context.Context, a *coreauth.Auth, req clipexec.Request, opts clipexec.Options) (clipexec.Response, error) {
	// req.Payload 已是提供商格式：调用上游并返回其 JSON。
	return clipexec.Response{Payload: []byte(`{"ok":true}`)}, nil
}

func (Executor) ExecuteStream(ctx context.Context, a *coreauth.Auth, req clipexec.Request, opts clipexec.Options) (*clipexec.StreamResult, error) {
	ch := make(chan clipexec.StreamChunk, 1)
	go func() {
		defer close(ch)
		ch <- clipexec.StreamChunk{Payload: []byte("data: {\"done\":true}\n\n")}
	}()
	// Headers：上游响应头，会透传给客户端。
	return &clipexec.StreamResult{Headers: http.Header{}, Chunks: ch}, nil
}

func (Executor) Refresh(ctx context.Context, a *coreauth.Auth) (*coreauth.Auth, error) {
	return a, nil // 静态密钥无需刷新
}

func (Executor) CountTokens(ctx context.Context, a *coreauth.Auth, req clipexec.Request, opts clipexec.Options) (clipexec.Response, error) {
	return clipexec.Response{Payload: []byte(`{"total_tokens":0}`)}, nil
}

// HttpRequest 为 req 注入提供商凭据并发送；调用方负责关闭响应体。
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

在启动服务前将执行器注册到核心管理器：

```go
store := sdkauth.NewFileTokenStore() // sdkauth 即 sdk/auth
store.SetBaseDir(cfg.AuthDir)
core := coreauth.NewManager(store, nil, nil)
core.RegisterExecutor(myprov.Executor{})

svc, err := cliproxy.NewBuilder().WithConfig(cfg).WithConfigPath(cfgPath).WithCoreAuthManager(core).Build()
```

当凭据的 `Provider` 为 `"myprov"` 时，管理器会把请求路由到你的执行器。服务只为内置提供商注册它自己的执行器。

## 2) 注册翻译器

处理器接受 OpenAI/Gemini/Claude/Codex 的入站格式。要支持新的提供商格式，需要在 `sdk/translator` 的默认注册表中注册转换函数。

方向很重要：
- 请求：从入站格式转换为提供商格式
- 响应：从提供商格式转换回入站格式

示例：OpenAI Chat → MyProv Chat 及其反向。

```go
package myprov

import (
	"context"

	sdktr "github.com/router-for-me/CLIProxyAPI/v8/sdk/translator"
)

const FMyProv = sdktr.Format("myprov.chat")

func init() {
	sdktr.Register(sdktr.FormatOpenAI, FMyProv,
		// 请求转换（model, rawJSON, stream）。返回错误会在调用上游之前拒绝该请求。
		func(model string, raw []byte, stream bool) ([]byte, error) {
			return convertOpenAIToMyProv(model, raw, stream)
		},
		// 响应转换（流式与非流式）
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

// 你的转换函数。
func convertOpenAIToMyProv(model string, raw []byte, stream bool) ([]byte, error) { return raw, nil }
func convertStreamMyProvToOpenAI(model string, orig, tr, raw []byte) [][]byte     { return [][]byte{raw} }
func convertMyProvToOpenAI(model string, orig, tr, raw []byte) []byte             { return raw }
```

当 OpenAI 处理器接到需要路由到 `myprov` 的请求时，流水线会自动应用已注册的转换。`ResponseTransform` 还有 `TokenCount`，用于令牌计数的响应。

## 3) 注册模型

通过全局模型注册表将模型暴露到 `/v1/models`，使用凭据 ID（客户端 ID）与提供商名称：

```go
models := []*cliproxy.ModelInfo{
	{ID: "myprov-pro-1", Object: "model", Type: "myprov", DisplayName: "MyProv Pro 1"},
}
cliproxy.GlobalModelRegistry().RegisterClient(authID, "myprov", models)
```

内置提供商会由内嵌服务器自动注册；自定义提供商请在启动时（例如加载凭据之后）或在凭据注册钩子中注册。

## 凭据与传输

- 使用 `Manager.SetRoundTripperProvider` 注入按账户的 `http.RoundTripper`（例如代理）。`Build` 会安装默认提供者，因此请在 `Build` 之后调用：
  ```go
  core.SetRoundTripperProvider(myProvider) // 按账户返回传输，返回 nil 则使用默认传输
  ```
- 原始 HTTP 请求可实现 `PrepareRequest`，或调用 `Manager.InjectCredentials(req, authID)` 设置请求头。

## 测试建议

- 开启请求日志：管理 API GET/PUT `/v8/management/config/observability/logs/request-log`（或 `/v0/management/request-log`）
- 切换调试日志：管理 API GET/PUT `/v8/management/config/observability/logs/debug`（或 `/v0/management/debug`）
- `config.yaml` 与认证目录的变化会被监听器自动热更新
