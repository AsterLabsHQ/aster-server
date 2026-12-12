package workitemkit

import "context"

type toolWriteKey struct{}

// WithToolWrite marks the transaction's call chain for additional restrictions.
// This marker can only narrow permissions. It is never proof of delegation.
func WithToolWrite(ctx context.Context) context.Context {
	return context.WithValue(ctx, toolWriteKey{}, true)
}

func IsToolWrite(ctx context.Context) bool {
	return ctx.Value(toolWriteKey{}) == true
}
