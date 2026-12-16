package util

import (
	"context"
	"time"
)

// MergeTimeout bounds the server-side merge on its own clock. The merge runs
// only after every chunk has been uploaded, so it must not be squeezed by
// whatever is left of the file-level upload budget: that budget is spent on
// transferring chunks, and a merge that starts with seconds to spare would
// fail after all the bandwidth was already paid for. A merge is a short
// server-side operation, so it gets seconds rather than the upload's minutes.
const MergeTimeout = 30 * time.Second

// NewMergeContext detaches the merge from the upload deadline while keeping the
// parent values. The merge is the last step of work that already succeeded, so
// it runs to its own bound instead of being abandoned half-way when the upload
// budget runs out.
func NewMergeContext(parent context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(parent), MergeTimeout)
}
