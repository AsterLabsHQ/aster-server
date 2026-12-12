package definitioncontract

import (
	"context"
	"database/sql"
)

// ProjectRecordFlowWriter pins immutable workflow snapshots into
// project_record_flows inside the caller's write transaction.
type ProjectRecordFlowWriter interface {
	PinRecordFlow(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64, typeID, flowKey string, snapshot []byte) error
}

// ProjectRecordFlowWriterFunc adapts a function to ProjectRecordFlowWriter.
type ProjectRecordFlowWriterFunc func(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64, typeID, flowKey string, snapshot []byte) error

func (fn ProjectRecordFlowWriterFunc) PinRecordFlow(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64, typeID, flowKey string, snapshot []byte) error {
	return fn(ctx, tx, tenantID, projectID, configRevision, typeID, flowKey, snapshot)
}

type recordFlowWriterKey struct{}

// WithProjectRecordFlowWriter attaches writer to ctx for transaction-bound
// project_record_flows writes.
func WithProjectRecordFlowWriter(ctx context.Context, writer ProjectRecordFlowWriter) context.Context {
	if writer == nil {
		return ctx
	}
	return context.WithValue(ctx, recordFlowWriterKey{}, writer)
}

// ProjectRecordFlowWriterFrom returns the project_record_flows writer bound to
// ctx, or nil if unset.
func ProjectRecordFlowWriterFrom(ctx context.Context) ProjectRecordFlowWriter {
	writer, _ := ctx.Value(recordFlowWriterKey{}).(ProjectRecordFlowWriter)
	return writer
}
