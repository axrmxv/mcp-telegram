package operations

import (
	"context"
	"mcp-telegram/internal/publication"
)

// Reconcile only the uncertain step. Never execute the rest of a batch.
func Reconcile(ctx context.Context, j Journal, id string, message, output int64, applied bool) error {
	r, e := j.Operation(ctx, id, false)
	if e != nil {
		return e
	}
	if r.State != "needs_review" {
		return publication.Code("operation_not_uncertain")
	}
	r.State = "failed"
	r.Error = "operator_confirmed_absent"
	if !applied && output != 0 {
		return invalid
	}
	if message == 0 && !applied && r.Editor != 0 && r.Decision == "" {
		r.Error = "review_closed_by_operator"
		return j.SaveOperation(ctx, &r)
	}
	for i, v := range r.Results {
		if v.State != "needs_review" || v.ID != message {
			continue
		}
		if applied {
			if (r.Request.transfer() && output <= 0) || (!r.Request.transfer() && output != 0) {
				return invalid
			}
			v.State = "succeeded"
			v.Output = output
			v.Error = ""
			r.State = "succeeded"
			r.Error = ""
			if i+1 < len(r.Results) {
				r.State = "failed"
				r.Error = "batch_incomplete"
			}
		} else {
			v.State = "failed"
			v.Error = r.Error
		}
		r.Results[i] = v
		return j.SaveOperation(ctx, &r)
	}
	// A crash between two confirmed operations leaves no in-flight object.
	if message == 0 && !applied {
		for _, v := range r.Results {
			if v.State == "needs_review" {
				return invalid
			}
		}
		r.Error = "batch_incomplete"
		return j.SaveOperation(ctx, &r)
	}
	return invalid
}
