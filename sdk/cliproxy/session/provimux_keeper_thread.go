package session

import "time"

// ProvimuxWithClaudeThreadOwner keeps the in-memory owner proof current while
// the keeper consumes its send permission. Normal lookup has already filled
// the cache. A concurrent expiration or eviction cannot trigger I/O here.
func ProvimuxWithClaudeThreadOwner(caller, previous, authID string, admit func() bool) bool {
	if previous == "" {
		return admit()
	}
	key := claudeThreadAuthKey(caller, previous)
	claudeThreadAuthCache.Lock()
	defer claudeThreadAuthCache.Unlock()
	owner, found := claudeThreadAuthCache.entries[key]
	return found && owner.authID == authID && time.Now().Before(owner.expiresAt) && admit()
}
