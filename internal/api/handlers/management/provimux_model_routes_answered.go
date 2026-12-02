package management

import (
	coreauth "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/auth"
)

// Provimux: `answered` on a route of GET /v8/management/provimux/model-routes (.github/provimux/design/answered-by.md
// 4.4; pui13/openapi.yaml, RouteAnswered): the same items as /v1/models?include=entries, with the time, behind the
// management key: every client key's record together (answered-by.md 4.4 as amended on 2026-11-27).

// provimuxRouteAnswered is one item: the entry those answers named (null: none) and when the last of them was stated.
type provimuxRouteAnswered struct {
	Entry *string `json:"entry"`
	At    string  `json:"at"`
}

// provimuxAnsweredTimes is the route's `answered`: what the answers of the credential authID (whose marker is marker)
// for model said, to every client key together; empty when nothing is recorded, nil (left out) without a marker or
// without a record (off, or a process Provimux's own main did not start).
func provimuxAnsweredTimes(marker *string, authID, model string) *[]provimuxRouteAnswered {
	if marker == nil || *marker == "" || !coreauth.ProvimuxRecordOn() {
		return nil
	}
	items := coreauth.ProvimuxAnsweredAll(authID, *marker, model)
	out := make([]provimuxRouteAnswered, 0, len(items))
	for _, item := range items {
		answered := provimuxRouteAnswered{At: item.At.UTC().Format("2006-01-02T15:04:05.000Z07:00")}
		if item.Entry != "" {
			entry := item.Entry
			answered.Entry = &entry
		}
		out = append(out, answered)
	}
	return &out
}
