package store

import (
	"context"

	"ones.local/backend/internal/definitionkit"
)

var defaultTestProjectRecordFlowWriter definitionkit.ProjectRecordFlowWriter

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
