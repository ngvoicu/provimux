package auth

import "testing"

func TestStreamCompletionTrackerResponsesMaxOutputTokens(t *testing.T) {
	cases := []struct {
		name            string
		chunks          []string
		wantCompleted   bool
		wantIncomplete  bool
		wantMaxOut      bool
		wantOtherIncomp bool
	}{
		{
			name:            "response.incomplete max_output_tokens preserves incomplete flag and allows provimux confirmation",
			chunks:          []string{"event: response.incomplete\ndata: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"r1\",\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n"},
			wantCompleted:   false,
			wantIncomplete:  true,
			wantMaxOut:      true,
			wantOtherIncomp: false,
		},
		{
			name: "split chunk max_output_tokens",
			chunks: []string{
				"data: {\"type\":\"response.incomplete\",\"response\":{\"status\":\"incomplete\",",
				"\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n",
			},
			wantCompleted:   false,
			wantIncomplete:  true,
			wantMaxOut:      true,
			wantOtherIncomp: false,
		},
		{
			name:            "response.completed with incomplete status and max_output_tokens",
			chunks:          []string{"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r2\",\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n"},
			wantCompleted:   false,
			wantIncomplete:  true,
			wantMaxOut:      true,
			wantOtherIncomp: false,
		},
		{
			name:            "response.incomplete content_filter rejected",
			chunks:          []string{"data: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"r3\",\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"content_filter\"}}}\n\n"},
			wantCompleted:   false,
			wantIncomplete:  true,
			wantMaxOut:      false,
			wantOtherIncomp: true,
		},
		{
			name:            "response.incomplete missing reason rejected",
			chunks:          []string{"data: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"r4\",\"status\":\"incomplete\"}}\n\n"},
			wantCompleted:   false,
			wantIncomplete:  true,
			wantMaxOut:      false,
			wantOtherIncomp: true,
		},
		{
			name:            "response.incomplete embedded response error rejected",
			chunks:          []string{"data: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"r5\",\"status\":\"incomplete\",\"error\":{\"message\":\"err\"},\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n"},
			wantCompleted:   false,
			wantIncomplete:  true,
			wantMaxOut:      false,
			wantOtherIncomp: true,
		},
		{
			name:            "duplicate reason key rejected",
			chunks:          []string{"data: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"r6\",\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\",\"reason\":\"content_filter\"}}}\n\n"},
			wantCompleted:   false,
			wantIncomplete:  true,
			wantMaxOut:      false,
			wantOtherIncomp: true,
		},
		{
			name:            "response.completed normal stays completed",
			chunks:          []string{"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r7\",\"status\":\"completed\"}}\n\n"},
			wantCompleted:   true,
			wantIncomplete:  false,
			wantMaxOut:      false,
			wantOtherIncomp: false,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var tracker streamCompletionTracker
			var comp, incomp, maxOut, otherIncomp bool
			for _, ch := range tc.chunks {
				c, i, m, o := tracker.observeDetailed([]byte(ch))
				comp = comp || c
				incomp = incomp || i
				maxOut = maxOut || m
				otherIncomp = otherIncomp || o
			}
			c, i, m, o := tracker.flushDetailed()
			comp = comp || c
			incomp = incomp || i
			maxOut = maxOut || m
			otherIncomp = otherIncomp || o
			if comp != tc.wantCompleted || incomp != tc.wantIncomplete || maxOut != tc.wantMaxOut || otherIncomp != tc.wantOtherIncomp {
				t.Fatalf("got (comp=%v, incomp=%v, maxOut=%v, otherIncomp=%v), want (%v, %v, %v, %v)",
					comp, incomp, maxOut, otherIncomp, tc.wantCompleted, tc.wantIncomplete, tc.wantMaxOut, tc.wantOtherIncomp)
			}
		})
	}
}
