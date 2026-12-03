package auth

// Provimux: session-route (.github/provimux/design/session-route.md 4.5). A binding's incarnation: a number the
// session cache gives a binding when it is made, kept while the binding lives (a refresh, a renewal by Pick on the same
// account, the aliases that survive a partial removal), and never given again. Whoever removes a binding (a client's
// release, a failure upstream rebinds on, the management API by session or by credential, a removed or disabled
// account, an eviction, the expiry) makes the next binding under the same key another incarnation, even on the same
// account. Every binding is made in one place, replaceAliasGroupsLocked, which calls provimuxBornLocked; so the book
// learns that a binding ended from the binding it finds, whoever ended it, without knowing the path that removed it.

// provimuxBornLocked is the incarnation of the binding replaceAliasGroupsLocked is about to store for authID under
// aliases: the one it already carries (copied from a binding that lives on), else that of the group it replaces on
// the same account (a renewal), else a new one. Under the cache's write lock, before the groups it replaces are removed.
func (c *SessionCache) provimuxBornLocked(authID string, aliases []string, carried uint64, previous []sessionEntry) uint64 {
	if carried != 0 {
		return carried
	}
	for _, group := range previous {
		if group.authID == authID && group.binding.provimuxBorn != 0 {
			return group.binding.provimuxBorn
		}
	}
	if len(aliases) > 0 {
		if existing, ok := c.groups[aliases[0]]; ok && existing.authID == authID && existing.binding.provimuxBorn != 0 &&
			c.now().Before(existing.expiresAt) {
			return existing.binding.provimuxBorn
		}
	}
	c.provimuxBirths++
	return c.provimuxBirths
}
