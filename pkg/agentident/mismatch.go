package agentident

import "context"

type mismatchKey struct{}

// WithMismatch puts on ctx that the request's agent type is not one its project
// expects (a models.AgentTypeMismatch), for the call's chat record.
func WithMismatch(ctx context.Context, flag string) context.Context {
	return context.WithValue(ctx, mismatchKey{}, flag)
}

// MismatchFrom returns the request's flag, "" for none.
func MismatchFrom(ctx context.Context) string {
	flag, _ := ctx.Value(mismatchKey{}).(string)
	return flag
}
