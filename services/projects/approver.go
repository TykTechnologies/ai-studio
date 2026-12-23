package projects

import "context"

type approverKey struct{}

// WithApprover carries who approves a pending agent member to
// PendingAgentMembers.ApprovePendingAgentMember. An approval that needs an
// administrator (a SPIFFE ID) is refused without it.
func WithApprover(ctx context.Context, userID uint) context.Context {
	return context.WithValue(ctx, approverKey{}, userID)
}

// Approver is the user WithApprover put in ctx, or 0 for nobody.
func Approver(ctx context.Context) uint {
	id, _ := ctx.Value(approverKey{}).(uint)
	return id
}
