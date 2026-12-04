package helps

import "github.com/router-for-me/CLIProxyAPI/v8/internal/config"

// PayloadProtocolMayMatch reports whether a payload rule for any model can match
// the outbound protocol under the executor's selector.
func PayloadProtocolMayMatch(configured, outbound string) bool {
	rule := config.PayloadModelRule{Name: "*", Protocol: configured}
	return payloadModelSelectorMatches(rule, "model", outbound, "", nil)
}
