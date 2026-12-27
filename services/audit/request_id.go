package audit

import "context"

type requestIDKey struct{}

// WithRequestID puts the id of the audit record of the request being served
// in ctx, so records written further down carry the same one.
func WithRequestID(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, requestIDKey{}, id)
}

// RequestIDFrom is the id WithRequestID put in ctx, or "".
func RequestIDFrom(ctx context.Context) string {
	id, _ := ctx.Value(requestIDKey{}).(string)
	return id
}

type actingUserKey struct{}

// WithActingUser puts the user whose request is being served in ctx, for the
// records of what follows from it and is written where the user is not passed
// on (a project's agents). Only what a user asks for sets it: without it, such
// a record names nobody.
func WithActingUser(ctx context.Context, userID uint) context.Context {
	return context.WithValue(ctx, actingUserKey{}, userID)
}

// ActingUserFrom is the user WithActingUser put in ctx, or 0 for nobody.
func ActingUserFrom(ctx context.Context) uint {
	id, _ := ctx.Value(actingUserKey{}).(uint)
	return id
}
