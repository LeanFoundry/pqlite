package wire

import "context"

type rearmKey struct{}

// WithRearm is ctx with f, which Rearm calls.
func WithRearm(ctx context.Context, f func() context.Context) context.Context {
	return context.WithValue(ctx, rearmKey{}, f)
}

// Rearm is the context for a statement that goes on after it caught a cancel, which has had its effect: the next cancel
// request and the closing of the connection end it again, as in PostgreSQL, where only the one interrupt is consumed.
// A context that the server did not make has no such successor, and the statement goes on without cancellation.
func Rearm(ctx context.Context) context.Context {
	if f, ok := ctx.Value(rearmKey{}).(func() context.Context); ok {
		return f()
	}
	return context.WithoutCancel(ctx)
}
