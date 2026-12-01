package cliproxy

import (
	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

func provimuxClaudeAdds1hCache(cfg *config.Config, auth *coreauth.Auth) bool {
	return executor.ClaudeAdds1hCacheTTL(cfg, auth)
}
