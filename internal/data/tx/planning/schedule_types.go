package planning

import (
	"context"
	"database/sql"
)

// NodeStartEventProof authorizes system attribution on work_item.node_activated
// events emitted inside a cross-project node start reconciliation transaction.
type NodeStartEventProof struct {
	Tx         *sql.Tx
	TenantID   string
	ProjectID  string
	RecordID   string
	Revision   int64
	WorkflowID string
	NodeID     string
	Attempt    int
}

type nodeStartEventProofKey struct{}

// WithNodeStartEventProof attaches proof to ctx for event attribution verification.
func WithNodeStartEventProof(ctx context.Context, proof NodeStartEventProof) context.Context {
	return context.WithValue(ctx, nodeStartEventProofKey{}, proof)
}

// NodeStartEventProofFrom returns the node-start event attribution proof on ctx, if any.
func NodeStartEventProofFrom(ctx context.Context) (NodeStartEventProof, bool) {
	proof, ok := ctx.Value(nodeStartEventProofKey{}).(NodeStartEventProof)
	return proof, ok
}
