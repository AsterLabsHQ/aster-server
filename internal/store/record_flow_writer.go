package store

import (
	"context"
	"errors"

	"ones.local/backend/internal/definitionkit"
)

var (
	errMissingProjectRecordFlowWriter  = errors.New("definition project record flow writer is required")
	defaultTestProjectRecordFlowWriter definitionkit.ProjectRecordFlowWriter
)

// WithProjectRecordFlowWriter injects the transaction-bound
// project_record_flows writer owned by the definition domain.
func WithProjectRecordFlowWriter(writer definitionkit.ProjectRecordFlowWriter) StoreOption {
	return func(s *Store) { s.recordFlowWriter = writer }
}

func (s *Store) withProjectRecordFlowWriter(ctx context.Context) context.Context {
	writer := s.recordFlowWriter
	if writer == nil {
		writer = defaultTestProjectRecordFlowWriter
	}
	return definitionkit.WithProjectRecordFlowWriter(ctx, writer)
}

func projectRecordFlowWriterFrom(ctx context.Context) (definitionkit.ProjectRecordFlowWriter, error) {
	writer := definitionkit.ProjectRecordFlowWriterFrom(ctx)
	if writer == nil {
		writer = defaultTestProjectRecordFlowWriter
	}
	if writer == nil {
		return nil, errMissingProjectRecordFlowWriter
	}
	return writer, nil
}
