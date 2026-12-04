package auth

// Provimux: session-route (.github/provimux/design/session-route.md 4.5). Each cache key gets its own incarnation
// when it becomes bound. It keeps that number while live on the same account, including when a peer alias is removed.
func provimuxPruneKeyBorn(aliases []string, born map[string]uint64) map[string]uint64 {
	if len(born) == 0 {
		return nil
	}
	pruned := make(map[string]uint64, len(aliases))
	for _, alias := range aliases {
		if birth := born[alias]; birth != 0 {
			pruned[alias] = birth
		}
	}
	return pruned
}

// provimuxBornLocked builds a fresh incarnation map under the cache's write lock, before replacing existing entries.
// Carried incarnations come from refreshes and partial removals that preserve the key and its account.
func (c *SessionCache) provimuxBornLocked(authID string, aliases []string, carried map[string]uint64) map[string]uint64 {
	now := c.now()
	born := make(map[string]uint64, len(aliases))
	for _, alias := range aliases {
		birth := carried[alias]
		if birth == 0 {
			if existing, ok := c.entries[alias]; ok && existing.authID == authID && now.Before(existing.expiresAt) {
				birth = existing.binding.provimuxKeyBorn[alias]
			}
		}
		if birth == 0 {
			c.provimuxBirths++
			birth = c.provimuxBirths
		}
		born[alias] = birth
	}
	return born
}
