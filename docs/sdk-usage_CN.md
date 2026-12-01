# CLI Proxy SDK 使用指南

`sdk/cliproxy` 包将代理能力以 Go 库的形式对外暴露，方便在其它服务中内嵌路由、鉴权、热更新与翻译层，而无需依赖可执行的 CLI 程序。

外部模块只能导入 `sdk/` 下的公开包：Go 不允许从其它模块导入 `internal/...`。下文只使用公开包。

## 安装与导入

模块路径是 `github.com/router-for-me/CLIProxyAPI/v8`（注意 `/v8`）。仅用这个路径得到的是上游 CLIProxyAPI。要内嵌 Provimux，保留该路径，并用 Provimux 的模块替换它，版本选基于同一 CLIProxyAPI 版本的 Provimux 发布：

```bash
go mod init example.com/embed
go mod edit -replace github.com/router-for-me/CLIProxyAPI/v8=github.com/ngvoicu/provimux/v8@v8.1.8-pmx.2
go get github.com/router-for-me/CLIProxyAPI/v8@v8.1.8
go mod tidy
```

`v8.1.8-pmx.2` 是 Provimux 的发布标签（见 [Releases](https://github.com/ngvoicu/provimux/releases)），`v8.1.8` 是它所基于的 CLIProxyAPI 版本。`replace` 只在主模块中生效：内嵌 Provimux 的库需要让其使用者加上同一行。

```go
import (
    "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy"
    "github.com/router-for-me/CLIProxyAPI/v8/sdk/config"
)
```

## 最小可用示例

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
		WithConfigPath("config.yaml"). // 绝对路径或工作目录相对路径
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

服务内部会管理配置与认证文件的监听、后台令牌刷新与优雅关闭。取消上下文即可停止服务。配置文件与可执行程序读取的相同：从 `config.example.yaml` 开始，并在 `access.api-keys` 下至少设置一个客户端密钥（在 Provimux 中，空列表会拒绝所有请求）。

## 服务器可选项（中间件、路由、日志）

这些选项位于 `sdk/api`（`api.ServerOption`），通过 `WithServerOptions` 传给构建器：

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
		// 追加全局中间件
		api.WithMiddleware(func(c *gin.Context) { c.Header("X-Embed", "1"); c.Next() }),
		// 提前调整 gin 引擎（如 CORS、trusted proxies）
		api.WithEngineConfigurator(func(e *gin.Engine) { e.ForwardedByClientIP = true }),
		// 在默认路由之后追加自定义路由
		api.WithRouterConfigurator(func(e *gin.Engine, _ *handlers.BaseAPIHandler, _ *config.Config) {
			e.GET("/healthz", func(c *gin.Context) { c.String(200, "ok") })
		}),
		// 覆盖请求日志的创建（启用/目录）
		api.WithRequestLoggerFactory(func(cfg *config.Config, cfgPath string) logging.RequestLogger {
			return logging.NewFileRequestLogger(true, "logs", filepath.Dir(cfgPath))
		}),
	).
	Build()
```

这些选项与 CLI 服务器内部用法保持一致。`sdk/api` 还提供 `WithLocalManagementPassword` 与 `WithKeepAliveEndpoint`。

## 管理 API（内嵌时）

- 仅当 `config.yaml` 中设置了 `management.secret-key` 时才会挂载管理端点；每个请求都需要该密钥。
- 默认只接受来自本机的请求。远程访问还需要 `management.allow-remote: true`。
- 端点列表见 [management-api-v8.md](management-api-v8.md)。内嵌服务器会在配置端口下暴露 `/v8/management`（以及旧的 `/v0/management`）。

## 使用核心鉴权管理器

服务内部使用核心 `auth.Manager`（包 `sdk/cliproxy/auth`）负责选择、执行、自动刷新。内嵌时可以传入自己的管理器，例如用来注册自己的执行器（见 [sdk-advanced_CN.md](sdk-advanced_CN.md)）：

```go
import (
	sdkauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/auth"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

store := sdkauth.NewFileTokenStore() // 服务默认使用的存储
store.SetBaseDir(cfg.AuthDir)
core := coreauth.NewManager(store, nil, nil) // selector 为 nil：轮询

svc, err := cliproxy.NewBuilder().
	WithConfig(cfg).
	WithConfigPath("config.yaml").
	WithCoreAuthManager(core).
	Build()
```

`Build` 会把管理器的按账户传输提供者设为默认值。要使用自己的提供者，请在 `Build` 之后设置：

```go
type myRTProvider struct{}

func (myRTProvider) RoundTripperFor(a *coreauth.Auth) http.RoundTripper {
	if a == nil || a.ProxyURL == "" {
		return nil // nil：使用默认传输
	}
	u, err := url.Parse(a.ProxyURL)
	if err != nil {
		return nil
	}
	return &http.Transport{Proxy: http.ProxyURL(u)}
}

core.SetRoundTripperProvider(myRTProvider{})
```

管理器提供编程式执行接口（`clipexec` 即 `sdk/cliproxy/executor`）：

```go
// 非流式
resp, err := core.Execute(ctx, []string{"gemini"}, req, opts) // req clipexec.Request, opts clipexec.Options

// 流式：返回 *clipexec.StreamResult，包含上游响应头与数据块通道
stream, err := core.ExecuteStream(ctx, []string{"gemini"}, req, opts)
if err == nil {
	for chunk := range stream.Chunks {
		if chunk.Err != nil { /* 流以错误结束 */ }
		_ = chunk.Payload
	}
}
```

说明：运行 `Service` 时会自动注册内置的提供商执行器；若仅单独使用 `Manager` 而不启动 HTTP 服务器，则需要自行实现并注册满足 `auth.ProviderExecutor` 的执行器。

## 自定义凭据来源

当凭据不在本地文件系统时，替换默认加载器：

```go
type memoryTokenProvider struct{}

func (p *memoryTokenProvider) Load(ctx context.Context, cfg *config.Config) (*cliproxy.TokenClientResult, error) {
	// 从内存/远端加载并返回数量统计
	return &cliproxy.TokenClientResult{}, nil
}

svc, err := cliproxy.NewBuilder().
	WithConfig(cfg).
	WithConfigPath("config.yaml").
	WithTokenClientProvider(&memoryTokenProvider{}).
	WithAPIKeyClientProvider(cliproxy.NewAPIKeyClientProvider()).
	Build()
```

## 启动钩子

无需修改内部代码即可观察生命周期：

```go
hooks := cliproxy.Hooks{
	OnBeforeStart: func(cfg *config.Config) { log.Infof("starting on :%d", cfg.Port) },
	OnAfterStart:  func(s *cliproxy.Service) { log.Info("ready") },
	// 另有：OnConfigApplied func(*cliproxy.Service, *config.Config)，每次配置重载之后调用。
}
svc, err := cliproxy.NewBuilder().WithConfig(cfg).WithConfigPath("config.yaml").WithHooks(hooks).Build()
```

## 关闭

`Run` 内部会延迟调用 `Shutdown`，因此只需取消父上下文即可。若需手动停止：

```go
ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
defer cancel()
_ = svc.Shutdown(ctx)
```

## 说明

- 热更新：`config.yaml` 与认证目录的变化会被自动侦测并应用。
- 请求日志可通过管理 API 在运行时开关。
- 本页以及 [sdk-advanced_CN.md](sdk-advanced_CN.md)、[sdk-access_CN.md](sdk-access_CN.md) 中的示例，可在同一个外部模块中针对上文所列发布一起编译。
