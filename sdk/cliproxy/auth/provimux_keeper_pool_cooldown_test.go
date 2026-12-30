package auth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/internal/provimux/keeperpin"
	cliproxyexecutor "github.com/router-for-me/CLIProxyAPI/v8/sdk/cliproxy/executor"
)

// streamErrorOfPinnedAccount ends a stream of one account with refusal and
// returns the error the stream delivers. A second account of the pool can
// answer, or cools for otherWait.
func streamErrorOfPinnedAccount(t *testing.T, guarded bool, otherWait time.Duration, refusal error) error {
	t.Helper()
	other, pinned := newIssue9365CodexAuth("other-"+t.Name()), newIssue9365CodexAuth("pinned-"+t.Name())
	manager := newIssue9365CodexManager(t, &customStreamMockExecutor{identifier: "codex"}, other, pinned)
	if otherWait > 0 {
		manager.MarkResult(context.Background(), Result{
			AuthID: other.ID, Provider: "codex", Model: issue9365CodexModel, RetryAfter: &otherWait, CredentialScope: true,
			Error: &Error{HTTPStatus: 429, Message: "other account cooling"},
		})
	}
	ctx := context.Background()
	if guarded {
		ctx = keeperpin.WithAttempt(ctx, &keeperpin.Attempt{Admit: func(*keeperpin.Wire) bool { return true }})
	}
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
		t.Fatal("the stream's error did not reach the client")
	}
	return got
}

// assertClientWait checks the Retry-After a keeper route sends for err, which
// counts down from want while the test runs. No wait means no header.
func assertClientWait(t *testing.T, err error, want time.Duration) {
	t.Helper()
	header := SafeResponseHeaders(err).Get("Retry-After")
	if want == 0 {
		if header != "" {
			t.Errorf("Retry-After = %s, want none", header)
		}
		return
	}
	seconds, errParse := strconv.Atoi(header)
	if left := time.Duration(seconds) * time.Second; errParse != nil || left > want || left < want-5*time.Second {
		t.Errorf("Retry-After = %q, want %.0f", header, want.Seconds())
	}
}

// An ordinary stream refused with a 429 states the pool's earliest recovery. A
// guarded refresh may only use the account it is pinned to, so another
// account's earlier recovery must not reach its error.
func TestKeeperPinStream429KeepsItsOwnAccountsReset(t *testing.T) {
	const otherReset, pinnedReset = 8 * time.Minute, 4 * time.Hour
	refusal := newIssue9365UsageLimit429(time.Now().Add(pinnedReset), pinnedReset)
	t.Run("ordinary", func(t *testing.T) {
		got := streamErrorOfPinnedAccount(t, false, otherReset, refusal)
		assertCodexEarliestPoolReset(t, got, time.Now().Add(otherReset), otherReset)
		assertClientWait(t, got, otherReset)
	})
	t.Run("guarded", func(t *testing.T) {
		got := streamErrorOfPinnedAccount(t, true, otherReset, refusal)
		if got.Error() != refusal.Error() {
			t.Errorf("guarded 429 = %s, want the pinned account's own %s", got, refusal)
		}
		if _, pool := PoolCooldownResetDeadline(got); pool {
			t.Error("guarded 429 carries the pool's recovery time")
		}
		assertClientWait(t, got, pinnedReset)
	})
}

// An ordinary stream refused as overloaded states no wait while another account
// can answer, else the pool's earliest recovery. A guarded refresh cannot use
// another account, so the client always gets the pinned account's own wait.
func TestKeeperPinStreamOverloadKeepsItsOwnAccountsWait(t *testing.T) {
	const pinnedWait = 45 * time.Second
	for _, other := range []struct {
		name               string
		wait, ordinaryWait time.Duration
	}{
		{"can answer", 0, 0},
		{"recovers sooner", 20 * time.Second, 20 * time.Second},
		{"recovers later", 8 * time.Minute, pinnedWait},
	} {
		for _, status := range []int{http.StatusBadGateway, http.StatusServiceUnavailable} {
			refusal := &issue7720RetryAfterError{status: status, message: "overloaded", retryAfter: pinnedWait}
			t.Run(fmt.Sprintf("other %s/%d ordinary", other.name, status), func(t *testing.T) {
				assertClientWait(t, streamErrorOfPinnedAccount(t, false, other.wait, refusal), other.ordinaryWait)
			})
			t.Run(fmt.Sprintf("other %s/%d guarded", other.name, status), func(t *testing.T) {
				got := streamErrorOfPinnedAccount(t, true, other.wait, refusal)
				var pool *poolRetryAfterError
				if !errors.Is(got, refusal) || errors.As(got, &pool) {
					t.Errorf("guarded error = %#v, want the pinned account's own, without the pool's recovery", got)
				}
				assertClientWait(t, got, pinnedWait)
			})
		}
	}
}
