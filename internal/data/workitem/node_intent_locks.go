package workitem

import (
	"context"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

type nodeIntentRoot struct {
	recordID string
	nodeID   string
	confirm  bool
}

func (access recordAccess) lockNodeIntentRoots(ctx context.Context, intentID string, shared bool) (bool, error) {
	tenantID, projectID := access.actor.TenantID(), access.projectID
	rows, err := access.tx.QueryContext(ctx, `SELECT record_id::text, node_id,
		COALESCE(input->>'action'='confirm' AND NOT (input ? 'values'),false)
		FROM record_node_intent_items
		WHERE (tenant_id,project_id,intent_id)=($1,$2,$3)
		ORDER BY record_id`, tenantID, projectID, intentID)
	roots, err := scanRows(rows, err, func(row scanner) (nodeIntentRoot, error) {
		var root nodeIntentRoot
		err := row.Scan(&root.recordID, &root.nodeID, &root.confirm)
		return root, err
	})
	if err != nil {
		return false, err
	}
	if shared && (len(roots) != 1 || !roots[0].confirm) {
		return false, ErrNodeIntentNeedsExclusiveProject
	}
	if len(roots) == 0 {
		return true, nil
	}
	ids := make([]string, len(roots))
	for i, root := range roots {
		ids[i] = root.recordID
	}
	// Lock the visible roots before claiming any intent rows: a completion
	// can resolve other intents attached to the same node attempt.
	rows, err = access.tx.QueryContext(ctx, `SELECT r.id::text FROM records r
		WHERE (r.tenant_id,r.project_id)=($1,$2) AND r.id=ANY($3::uuid[]) AND `+
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(5), authzsql.Active)+
		` ORDER BY r.id FOR NO KEY UPDATE OF r NOWAIT`, tenantID, projectID, ids, access.memberID(), access.admin)
	locked, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if code, _ := platformdb.SQLState(err); code == "55P03" {
		return false, ErrNodeIntentScopeBusy
	}
	if err != nil {
		return false, err
	}
	if len(locked) != len(roots) {
		// A permission group can change independently of the project lock.
		// A later grant cannot admit a root we did not actually lock.
		return false, nil
	}
	if !shared {
		return true, nil
	}
	canShare, err := access.canShareNodeIntent(ctx, roots[0])
	if err == nil && !canShare {
		return false, ErrNodeIntentNeedsExclusiveProject
	}
	return err == nil, err
}

func (access recordAccess) canShareNodeIntent(ctx context.Context, root nodeIntentRoot) (bool, error) {
	tenantID, projectID := access.actor.TenantID(), access.projectID
	flow, err := recordNodeFlow(ctx, access.tx, tenantID, projectID, root.recordID)
	if err != nil || flow == nil || flow.NodeFlow == nil {
		return false, err
	}
	if slices.ContainsFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool {
		return node.AutoCompleteOnDeliverables || node.PlanDeliverables != nil
	}) {
		return false, nil
	}
	if !slices.ContainsFunc(flow.NodeFlow.Nodes, func(node configmodel.ProjectWorkflowNode) bool {
		return node.ID == root.nodeID && node.Completion == "any"
	}) {
		return false, nil
	}
	// This root cannot wake neighboring records or append recipient batches.
	// Project scope protects topology changes. The root lock protects follow
	// membership and review gate creation until its attempt is finalized.
	var local bool
	err = access.tx.QueryRowContext(ctx, `SELECT
		NOT EXISTS (SELECT 1 FROM entity_types
			WHERE (tenant_id,project_id)=($1,$2) AND visibility_rules @? '$[*].relatedParticipants[*]')
		AND NOT EXISTS (SELECT 1 FROM record_followers
			WHERE (tenant_id,project_id,record_id)=($1,$2,$3))
		AND NOT EXISTS (SELECT 1 FROM record_plan_generated_deliverables
			WHERE (tenant_id,project_id)=($1,$2) AND (source_id=$3 OR deliverable_id=$3))
		AND NOT EXISTS (SELECT 1 FROM record_review_issues
			WHERE (tenant_id,project_id,issue_record_id)=($1,$2,$3))
		AND NOT EXISTS (SELECT 1 FROM record_plan_activity_dependencies
			WHERE (tenant_id,project_id)=($1,$2) AND (target_record_id=$3 OR predecessor_record_id=$3))
		AND NOT EXISTS (SELECT 1 FROM tasks
			WHERE (tenant_id,project_id)=($1,$2) AND (id=$3 OR owner_id=$3))`,
		tenantID, projectID, root.recordID).Scan(&local)
	return local, err
}
