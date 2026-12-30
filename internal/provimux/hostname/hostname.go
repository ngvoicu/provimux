// Package hostname normalizes request hosts for entry attribution.
package hostname

import "strings"

// LowerASCII returns the lowercase host, or "" for non-ASCII input. Check bytes
// first because Unicode case conversion can turn lookalikes into trusted names.
func LowerASCII(host string) string {
	for i := range len(host) {
		if host[i] >= 0x80 {
			return ""
		}
	}
	return strings.ToLower(host)
}
