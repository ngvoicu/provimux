package helps

import "testing"

func TestPayloadProtocolMayMatch(t *testing.T) {
	for _, tt := range []struct {
		configured, outbound string
		want                 bool
	}{
		{"claude", "claude", true},
		{" Claude ", "CLAUDE", true},
		{"claude", "openai", false},
		{"", "openai", true},
		{"claude", "", true},
		{"", "", true},
		{"", "future-protocol", true},
		{"future-protocol", "future-protocol", true},
		{"future-protocol", "claude", false},
	} {
		if got := PayloadProtocolMayMatch(tt.configured, tt.outbound); got != tt.want {
			t.Errorf("PayloadProtocolMayMatch(%q, %q) = %t, want %t", tt.configured, tt.outbound, got, tt.want)
		}
	}
}
