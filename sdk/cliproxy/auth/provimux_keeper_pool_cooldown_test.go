package auth

import (
	"context"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// An ordinary stream refused with a 429 states the pool's earliest recovery. A
// guarded refresh may only use the account it is pinned to, so another
// account's earlier recovery must not reach its error.
func TestKeeperPinStream429KeepsItsOwnAccountsReset(t *testing.T) {
	const otherReset, pinnedReset = 8 * time.Minute, 4 * time.Hour
	for _, guarded := range []bool{false, true} {
		name := "ordinary"
		if guarded {
			name = "guarded"
		}
		t.Run(name, func(t *testing.T) {
			other, pinned := newIssue9365CodexAuth("keeper-429-other-"+name), newIssue9365CodexAuth("keeper-429-pinned-"+name)
			manager := newIssue9365CodexManager(t, &customStreamMockExecutor{identifier: "codex"}, other, pinned)
			delay := otherReset
			manager.MarkResult(context.Background(), Result{
				AuthID: other.ID, Provider: "codex", Model: issue9365CodexModel, RetryAfter: &delay, CredentialScope: true,
				Error: &Error{HTTPStatus: 429, Message: "other account cooling"},
			})

			ctx := context.Background()
			if guarded {
				ctx = keeperpin.WithAttempt(ctx, &keeperpin.Attempt{Admit: func(*keeperpin.Wire) bool { return true }})
			}
			refusal := newIssue9365UsageLimit429(time.Now().Add(pinnedReset), pinnedReset)
			chunks := make(chan cliproxyexecutor.StreamChunk, 1)
			chunks <- cliproxyexecutor.StreamChunk{Err: refusal}
			close(chunks)
			current, _ := manager.GetByID(pinned.ID)
			stream := manager.wrapStreamResultWithCancel(ctx, current, "codex", issue9365CodexModel, issue9365CodexModel, nil, nil, chunks,
				OAuthModelAliasResult{}, false, cliproxyexecutor.Options{Stream: true}, manager.nextExecutionSeq(), nil)
			var got error
			for chunk := range stream.Chunks {
				got = chunk.Err
			}
			if got == nil {
				t.Fatal("the stream's 429 did not reach the client")
			}
			if !guarded {
				assertCodexEarliestPoolReset(t, got, time.Now().Add(otherReset), otherReset)
				return
			}
			if got.Error() != refusal.Error() {
				t.Errorf("guarded 429 = %s, want the pinned account's own %s", got, refusal)
			}
			if _, pool := PoolCooldownResetDeadline(got); pool {
				t.Error("guarded 429 carries the pool's recovery time")
			}
		})
	}
}
