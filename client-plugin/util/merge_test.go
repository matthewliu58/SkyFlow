package util

import (
	"context"
	"testing"
	"time"
)

type mergeCtxKey string

// The upload budget is spent on transferring chunks. A merge that starts after
// the parent already expired must still get its own full budget, otherwise all
// the bandwidth paid for the chunks is wasted.
func TestNewMergeContextOutlivesExpiredParent(t *testing.T) {
	parent, cancel := context.WithTimeout(context.Background(), time.Millisecond)
	defer cancel()
	time.Sleep(5 * time.Millisecond)

	mergeCtx, cancelMerge := NewMergeContext(parent)
	defer cancelMerge()

	if err := mergeCtx.Err(); err != nil {
		t.Fatalf("an expired upload must not fail the merge: %v", err)
	}
	deadline, ok := mergeCtx.Deadline()
	if !ok {
		t.Fatal("merge context must carry its own deadline")
	}
	if remaining := time.Until(deadline); remaining < MergeTimeout-time.Second {
		t.Fatalf("merge budget = %v, want about %v", remaining, MergeTimeout)
	}
}

func TestNewMergeContextOutlivesCanceledParent(t *testing.T) {
	parent, cancel := context.WithCancel(context.Background())
	cancel()

	mergeCtx, cancelMerge := NewMergeContext(parent)
	defer cancelMerge()

	select {
	case <-mergeCtx.Done():
		t.Fatal("a canceled parent must not cancel the merge")
	default:
	}
}

func TestNewMergeContextKeepsParentValues(t *testing.T) {
	parent := context.WithValue(context.Background(), mergeCtxKey("trace"), "abc")

	mergeCtx, cancelMerge := NewMergeContext(parent)
	defer cancelMerge()

	if got := mergeCtx.Value(mergeCtxKey("trace")); got != "abc" {
		t.Fatalf("value = %v, want abc", got)
	}
}

func TestNewMergeContextCancelReleases(t *testing.T) {
	mergeCtx, cancelMerge := NewMergeContext(context.Background())
	cancelMerge()

	if mergeCtx.Err() == nil {
		t.Fatal("cancel must release the merge context")
	}
}
