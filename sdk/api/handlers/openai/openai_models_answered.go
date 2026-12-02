package openai

import (
	"github.com/gin-gonic/gin"
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Provimux: `answered` on an account row of GET /v1/models?include=entries (.github/provimux/design/answered-by.md
// 4.4; prices-and-cache/openapi.yaml, Answered). A row gives what this credential's answers for this model to the
// caller's own key named, by day: one client cannot watch another's through the list. Callers without a key share
// one record.

// modelAnswered is one item: the entry those answers named (null: none) and the day, in UTC, of the last of them.
type modelAnswered struct {
	Entry *string `json:"entry"`
	On    string  `json:"on"`
}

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

// provimuxAnsweredDays is the row's `answered`: empty when nothing is recorded, nil (left out) without a marker or
// without a record (off, or a process Provimux's own main did not start). It keeps an entry once, at its newest item.
func provimuxAnsweredDays(client, credential, marker, model string) *[]modelAnswered {
	if marker == "" || !coreauth.ProvimuxRecordOn() {
		return nil
	}
	items := coreauth.ProvimuxAnswered(client, credential, marker, model)
	out := make([]modelAnswered, 0, len(items))
	seen := map[string]bool{}
	for _, item := range items {
		if seen[item.Entry] {
			continue
		}
		seen[item.Entry] = true
		answered := modelAnswered{On: item.At.UTC().Format("2006-01-02")}
		if item.Entry != "" {
			entry := item.Entry
			answered.Entry = &entry
		}
		out = append(out, answered)
	}
	return &out
}
