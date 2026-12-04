package openai

import (
	"github.com/gin-gonic/gin"
	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/readings"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// provimuxCallerRef is the record's reference of the key the request was authenticated with; "" without one.
func provimuxCallerRef(c *gin.Context) string {
	if c == nil {
		return ""
	}
	if key, exists := c.Get("userApiKey"); exists {
		if text, ok := key.(string); ok {
			return coreauth.ProvimuxClientRef(text)
		}
	}
	return ""
}

// provimuxAnsweredRefs returns deduplicated non-null entry refs newest first,
// scoped strictly to (caller key, credential, marker, requested model).
// Always returns a non-nil slice so JSON encodes [] rather than null.
func provimuxAnsweredRefs(client, credential, marker, model string) []readings.Ref {
	out := []readings.Ref{}
	if marker == "" || !coreauth.ProvimuxRecordOn() {
		return out
	}
	items := coreauth.ProvimuxAnswered(client, credential, marker, model)
	seen := make(map[string]bool, len(items))
	for _, item := range items {
		if item.Entry == "" || seen[item.Entry] {
			continue
		}
		seen[item.Entry] = true
		out = append(out, readings.Ref(item.Entry))
	}
	return out
}
