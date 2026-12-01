package cliproxy

import (
	"context"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/savings"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// provimuxSavingsEntries lets Savings read, on a usage record's context, the entry the answer named (answered-by.md 4,
// the same rules as X-Provimux-Entry): each row stands under it, and is priced by providers.dev for it.
func provimuxSavingsEntries(manager *coreauth.Manager) {
	if manager == nil {
		return
	}
	savings.SetEntryOf(func(ctx context.Context, authID string) string {
		auth, ok := manager.GetByID(authID)
		if !ok {
			return ""
		}
		return coreauth.ProvimuxEntryOfAttempt(ctx, auth)
	})
}
