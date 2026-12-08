package store

import (
	"context"

	"ones.local/backend/internal/searchkit"
)

// WithSearchWriter injects transaction-bound search_documents commands owned by
// the search domain into legacy Store write transactions.
func WithSearchWriter(writer searchkit.Writer) StoreOption {
	return func(s *Store) { s.searchWriter = writer }
}

func (s *Store) withSearchWriter(ctx context.Context) context.Context {
	if s == nil || s.searchWriter == nil {
		return ctx
	}
	return searchkit.WithWriter(ctx, s.searchWriter)
}
