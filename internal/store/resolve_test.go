//go:build (linux && !android) || (darwin && !ios)

package store

import (
	"math"
	"strings"
	"testing"
)

func TestResolveCommitUsesOnlyTheExpectedRevisionReceipt(t *testing.T) {
	// The retained window for revision 257 begins at result revision 2.
	state := commitTestSnapshot(t, 257)
	first, latest := state.recentCommits[0], state.recentCommits[len(state.recentCommits)-1]
	s := openAuthorityAPITest(t, state)
	readyStoreTest(t, s)
	token := func(receipt commitReceipt) CommitToken {
		return CommitToken{
			StoreID: receipt.storeID, BaseRevision: receipt.baseRevision, CommitID: receipt.commitID,
			FingerprintVersion: receipt.fingerprintVersion, Fingerprint: receipt.fingerprint,
		}
	}
	alter := func(base CommitToken, fn func(*CommitToken)) CommitToken {
		fn(&base)
		return base
	}
	for _, tt := range []struct {
		name    string
		token   CommitToken
		outcome ResolutionOutcome
		reason  ResolutionReason
		errKind string
		rev     uint64
	}{
		{"oldest retained", token(first), ResolutionConfirmed, ResolutionMatchedReceipt, "", 2},
		{"most recent", token(latest), ResolutionConfirmed, ResolutionMatchedReceipt, "", 257},
		{"elapsed 256 actual changes", alter(token(first), func(c *CommitToken) { c.BaseRevision-- }), ResolutionUncertain, ResolutionReceiptExpired, "", 0},
		{"different CommitID at expected revision", alter(token(latest), func(c *CommitToken) { c.CommitID += "-other" }), ResolutionNotApplied, ResolutionOtherCommit, "", 0},
		{"same token conflicting digest", alter(token(latest), func(c *CommitToken) { c.Fingerprint = strings.Repeat("a", 64) }), ResolutionUncertain, ResolutionTokenConflict, "token_conflict", 0},
		{"verified base", alter(token(latest), func(c *CommitToken) { c.BaseRevision = state.revision }), ResolutionNotApplied, ResolutionVerifiedBase, "", 0},
		{"future base", alter(token(latest), func(c *CommitToken) { c.BaseRevision = state.revision + 1 }), ResolutionUncertain, ResolutionFutureBase, "", 0},
		{"future max", alter(token(latest), func(c *CommitToken) { c.BaseRevision = math.MaxUint64 }), ResolutionUncertain, ResolutionFutureBase, "", 0},
		{"other store", alter(token(latest), func(c *CommitToken) { c.StoreID = modelStoreID }), ResolutionUncertain, ResolutionStoreMismatch, "store_mismatch", 0},
		{"malformed token", alter(token(latest), func(c *CommitToken) { c.Fingerprint = "invalid" }), ResolutionUncertain, ResolutionInvalidToken, "invalid_command", 0},
	} {
		t.Run(tt.name, func(t *testing.T) {
			result, err := s.ResolveCommit(tt.token)
			if tt.errKind != "" {
				requireFilesystemError(t, err, tt.errKind, nil)
			} else if err != nil {
				t.Fatal(err)
			}
			if result.Outcome != tt.outcome || result.Reason != tt.reason {
				t.Fatalf("ResolveCommit = %+v, want outcome %q and reason %q", result, tt.outcome, tt.reason)
			}
			if tt.rev == 0 {
				if result.Receipt != nil {
					t.Fatalf("inconclusive result leaked receipt: %+v", result.Receipt)
				}
			} else if result.Receipt == nil || result.Receipt.ResultRevision != tt.rev ||
				result.Receipt.CommitID != tt.token.CommitID || result.Receipt.Fingerprint != tt.token.Fingerprint {
				t.Fatalf("wrong receipt: %+v", result.Receipt)
			} else {
				result.Receipt.JobID = "caller-mutation"
			}
			if s.blocked != nil {
				t.Fatalf("token outcome blocked healthy store: %v", s.blocked)
			}
		})
	}
}

func TestResolveCommitAtMaxUint64AndMissingRetainedReceipt(t *testing.T) {
	initial := commitTestSnapshot(t, math.MaxUint64)
	s := openAuthorityAPITest(t, initial)
	readyStoreTest(t, s)
	token := CommitToken{
		StoreID: initial.storeID, BaseRevision: math.MaxUint64, CommitID: "commit",
		FingerprintVersion: 1, Fingerprint: strings.Repeat("a", 64),
	}
	got, err := s.ResolveCommit(token)
	if err != nil || got.Outcome != ResolutionNotApplied || got.Reason != ResolutionRevisionExhausted || got.Receipt != nil {
		t.Fatalf("maximum revision = %+v, %v", got, err)
	}
	// A valid file cannot omit a retained slot. Exercise the runtime
	// integrity check separately without changing the last confirmed file.
	s.mu.Lock()
	s.snapshot.recentCommits = s.snapshot.recentCommits[1:]
	s.mu.Unlock()
	token.BaseRevision--
	got, err = s.ResolveCommit(token)
	requireFilesystemError(t, err, "invalid_snapshot", nil)
	if got.Outcome != ResolutionUncertain || got.Receipt != nil {
		t.Fatalf("broken window resolved: %+v", got)
	}
	_, _, err = s.List()
	requireFilesystemError(t, err, "store_blocked", nil)
}
