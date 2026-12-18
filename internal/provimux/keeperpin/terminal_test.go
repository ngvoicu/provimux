package keeperpin

import "testing"

func TestStampWritesAccountAndBilling(t *testing.T) {
	const stop = `{"type":"message_stop"}`
	const marker = "a.abcdefghijklmnopqrst"
	for _, tc := range []struct {
		billing *string
		want    string
	}{
		{new("included"), `{"type":"message_stop","provimux_account":"` + marker + `","provimux_billing_mode":"included"}`},
		{new("usage_credits"), `{"type":"message_stop","provimux_account":"` + marker + `","provimux_billing_mode":"usage_credits"}`},
		{nil, `{"type":"message_stop","provimux_account":"` + marker + `","provimux_billing_mode":null}`},
	} {
		got, err := Stamp([]byte(stop), marker, tc.billing)
		if err != nil || string(got) != tc.want {
			t.Fatalf("Stamp = %s, %v; want %s", got, err, tc.want)
		}
	}
}

func TestUpstreamReceiptFieldIsNoMessage(t *testing.T) {
	const message = `{"type":"message","id":"msg_1","role":"assistant","model":"m","content":[],"stop_reason":"end_turn","usage":{}`
	if !Message([]byte(message + `}`)) {
		t.Fatal("plain Message rejected")
	}
	for _, field := range []string{
		`"provimux_account":"a.aaaaaaaaaaaaaaaaaaaa"`, `"provimux_billing_mode":"included"`, `"provimux_answered_attempt":{}`,
	} {
		if Message([]byte(message + "," + field + "}")) {
			t.Errorf("a Message carrying an upstream %s was accepted", field)
		}
	}
}
