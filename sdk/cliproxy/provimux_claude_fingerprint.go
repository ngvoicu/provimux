package cliproxy

import (
	_ "unsafe" // go:linkname

	"github.com/router-for-me/CLIProxyAPI/v8/internal/config"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"

	// The executors' package: the functions linked below are its own.
	_ "github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor"
)

// Provimux: contract 2's adds is the executors' own decision to give each cache breakpoint they own the 1-hour ttl
// (claude_executor_execute.go, claude_executor_stream.go: claudeAdds1hCacheTTL): a cloaked request (the hour is part of
// Claude Code's disguise; with cloaking off for the account, no hour), Claude Code's fingerprint, on an account (the one
// its bearer bills to) whose latest answer confirming either did not confirm usage credits (claude_credits_cache.go).
// The executors' package is upstream's and the owner's patches, and no layer commit may change it (SYNC.md, guard.sh's
// protected paths), so the functions they call are linked here by name, not copied: claudeCreds, the credential the
// Claude executor signs with, resolveClaudeFingerprintPolicy, the fingerprint, claudeAccountCloaked, the executor's
// cloaking decision for a client that is not Claude Code itself (resolveClaudeWirePolicy's Cloak, which the executor
// paths receive as "cloaked"), and claudeAdds1hCacheTTL, the decision itself. Kimi's executor sends a Claude-format
// request through the same Claude executor, so the same decision holds there. TestProvimuxAddsFollowTheExecutor sends
// what adds states and fails if the two ever part (a changed signature or policy layout included).

// provimuxClaudeFingerprintPolicy has the layout of the executors' claudeFingerprintPolicy (claude_fingerprint_policy.go):
// the same fields, in the same order.
type provimuxClaudeFingerprintPolicy struct {
	AuthIsOAuthToken     bool
	ProfileClaudeCodeCLI bool
	UseOAuthBetas        bool
	ApplyCLIIdentity     bool
	SynthesizeIdentity   bool
	MCPAlias             bool
	InjectDiagnostics    bool
	OAuthCancellation    bool
}

//go:linkname provimuxClaudeCreds github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor.claudeCreds
func provimuxClaudeCreds(a *coreauth.Auth) (apiKey, baseURL string)

//go:linkname provimuxResolveClaudeFingerprintPolicy github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor.resolveClaudeFingerprintPolicy
func provimuxResolveClaudeFingerprintPolicy(cfg *config.Config, auth *coreauth.Auth, apiKey string) provimuxClaudeFingerprintPolicy

//go:linkname provimuxClaudeAccountCloaked github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor.claudeAccountCloaked
func provimuxClaudeAccountCloaked(cfg *config.Config, auth *coreauth.Auth, apiKey string) bool

//go:linkname provimuxClaudeAdds1hCacheTTL github.com/router-for-me/CLIProxyAPI/v8/internal/runtime/executor.claudeAdds1hCacheTTL
func provimuxClaudeAdds1hCacheTTL(fp provimuxClaudeFingerprintPolicy, cloaked bool, auth *coreauth.Auth) bool

// provimuxClaudeAdds1hCache is the executors' decision for auth now: claudeAdds1hCacheTTL on the policy
// resolveClaudeFingerprintPolicy gives and the cloaking claudeAccountCloaked gives, both for the credential claudeCreds
// gives, as both Claude executor paths take them.
func provimuxClaudeAdds1hCache(cfg *config.Config, auth *coreauth.Auth) bool {
	if auth == nil {
		return false
	}
	apiKey, _ := provimuxClaudeCreds(auth)
	return provimuxClaudeAdds1hCacheTTL(provimuxResolveClaudeFingerprintPolicy(cfg, auth, apiKey), provimuxClaudeAccountCloaked(cfg, auth, apiKey), auth)
}
