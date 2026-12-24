package definition

import (
	"context"
	"database/sql"

	definitiontx "github.com/AsterLabsHQ/aster-server/internal/data/tx/definition"
)

// PinRecordFlowTx inserts an immutable workflow snapshot into
// project_record_flows inside the caller's write transaction. A configuration
// that did not change the definition has no flows yet; the colors come from the
// last one that did.
func PinRecordFlowTx(ctx context.Context, tx *sql.Tx, tenantID, projectID string, configRevision int64, typeID, flowKey string, snapshot []byte) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO project_record_flows (tenant_id, project_id, config_revision, type_id, flow_key, snapshot, status_colors)
		VALUES ($1, $2, $3, $4, $5, $6, (SELECT earlier.status_colors FROM project_record_flows earlier
			WHERE (earlier.tenant_id, earlier.project_id, earlier.type_id, earlier.flow_key) = ($1, $2, $4, $5)
				AND earlier.config_revision < $3 AND earlier.status_colors IS NOT NULL
			ORDER BY earlier.config_revision DESC LIMIT 1))
		ON CONFLICT (tenant_id, project_id, config_revision, type_id, flow_key) DO NOTHING`,
		tenantID, projectID, configRevision, typeID, flowKey, string(snapshot))
	return err
}

// RecordFlowWriter returns the transaction-bound project_record_flows writer
// owned by the definition domain.
func RecordFlowWriter() definitiontx.ProjectRecordFlowWriter {
	return definitiontx.ProjectRecordFlowWriterFunc(PinRecordFlowTx)
}
