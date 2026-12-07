package store

import (
	"context"
	"errors"

	"ones.local/backend/internal/reviewkit"
)

var errMissingReviewWriter = errors.New("review transaction writer is required")

// WithReviewWriter injects transaction-bound review gate queries and writes.
func WithReviewWriter(writer reviewkit.Writer) StoreOption {
	return func(s *Store) { s.reviewWriter = writer }
}

func (s *Store) withReviewWriter(ctx context.Context) context.Context {
	return reviewkit.WithWriter(ctx, s.reviewWriter)
}
