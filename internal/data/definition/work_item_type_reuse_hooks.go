package definition

import (
	"context"
	"database/sql"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
)

func scanWorkItemTypeReuseComponent(row scanner) (ReuseComponentMapping, error) {
	var item ReuseComponentMapping
	err := row.Scan(&item.Source.Kind, &item.Source.ID, &item.Local.ID, &item.Key, &item.Claimed)
	item.Local.Kind = item.Source.Kind
	return item, err
}

func (scope configScope) checkWorkItemTypeReuseClaims(ctx context.Context, revision int64, definition definitionbiz.ProjectDefinition) error {
	rows, err := scope.tx.QueryContext(ctx, `SELECT kind,source_id,local_id,local_key,claimed
		FROM work_item_type_reuse_components WHERE (tenant_id,target_project_id)=($1,$2)
		AND claimed AND reuse_id IS DISTINCT FROM NULLIF($3,'')::uuid ORDER BY kind,local_id`, scope.args(scope.reuseWriteID)...)
	claims, err := querySpaceRows(rows, err, scanWorkItemTypeReuseComponent)
	if err != nil || len(claims) == 0 {
		return err
	}
	current, err := loadProjectDefinition(ctx, scope.tx, scope.tenant, scope.project, revision)
	if err != nil {
		return err
	}
	return configengine.CheckWorkItemTypeReuseClaims(current, definition, claims)
}

// A new source release can resolve a reuse issue. A local publication can
// also clear a draft blocker or a stopped sync targeting that project.
// Worker publications wake outgoing links only. The ordered selection
// serializes overlapping source and target updates to the same reuse rows.
func wakeWorkItemTypeReusesAfterPublication(ctx context.Context, tx *sql.Tx, tenantID, projectID, templateID string,
	includeIncoming bool,
) error {
	_, err := tx.ExecContext(ctx, `WITH candidates AS (
		SELECT target_project_id, id FROM work_item_type_reuses
		WHERE tenant_id=$1 AND state IN ('active','blocked')
		AND (next_attempt_at IS NULL OR next_attempt_at>statement_timestamp())
		AND (source_project_id=$2 OR source_template_id=$3
			OR ($4 AND target_project_id=$2 AND (next_attempt_at IS NULL OR last_issue_code='work_item_type_reuse_local_draft')))
		ORDER BY target_project_id COLLATE "C", id FOR UPDATE
	)
	UPDATE work_item_type_reuses AS reuse
	SET next_attempt_at=statement_timestamp(),
		consecutive_failures=CASE WHEN reuse.next_attempt_at IS NULL THEN 0 ELSE reuse.consecutive_failures END,
		updated_at=CASE WHEN reuse.next_attempt_at IS NULL THEN statement_timestamp() ELSE reuse.updated_at END
	FROM candidates
	WHERE (reuse.tenant_id, reuse.target_project_id, reuse.id)=($1, candidates.target_project_id, candidates.id)`,
		tenantID, projectID, templateID, includeIncoming)
	return err
}

func (scope configScope) enqueueProjectWorkflowUpgrade(ctx context.Context, actor definitionbiz.Actor, revision int64, typeID string) error {
	_, err := scope.tx.ExecContext(ctx, `INSERT INTO project_workflow_upgrade_jobs (tenant_id,project_id,definition_revision,actor_member_id,type_id)
		VALUES ($1,$2,$3,$4,NULLIF($5,''))`, scope.args(revision, actor.MemberID(), typeID)...)
	return err
}
