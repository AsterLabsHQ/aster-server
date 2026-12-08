package store

import (
	"context"

	"ones.local/backend/internal/reviewkit"
)

// WithReviewWriter injects transaction-bound review gate queries and writes.
func WithReviewWriter(writer reviewkit.Writer) StoreOption {
	return func(s *Store) { s.reviewWriter = writer }
}

func (s *Store) withReviewWriter(ctx context.Context) context.Context {
	return reviewkit.WithWriter(ctx, s.reviewWriter)
}
