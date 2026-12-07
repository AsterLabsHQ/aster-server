package store

import (
	"context"
	"errors"

	"ones.local/backend/internal/viewskit"
)

type viewsWriterKey struct{}

var (
	errMissingViewsWriter  = errors.New("views transaction writer is required")
	defaultTestViewsWriter viewskit.Writer
)

// WithViewsWriter injects transaction-bound views writes used by project
// creation, definition publication, and template upgrade publication.
func WithViewsWriter(writer viewskit.Writer) StoreOption {
	return func(s *Store) { s.viewsWriter = writer }
}

func (s *Store) withViewsWriter(ctx context.Context) context.Context {
	if s.viewsWriter == nil {
		return ctx
	}
	return context.WithValue(ctx, viewsWriterKey{}, s.viewsWriter)
}

func viewsWriterFrom(ctx context.Context) (viewskit.Writer, error) {
	writer, _ := ctx.Value(viewsWriterKey{}).(viewskit.Writer)
	if writer == nil {
		writer = defaultTestViewsWriter
	}
	if writer == nil {
		return nil, errMissingViewsWriter
	}
	return writer, nil
}
