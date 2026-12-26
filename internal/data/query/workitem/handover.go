package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

func (s *projectReader) PreviewMemberHandover(ctx context.Context, actor workitemmodel.Actor, projectID string, input workitemmodel.MemberHandoverInput) (workitemquery.MemberHandoverPreview, error) {
	var result workitemquery.MemberHandoverPreview
	input, err := input.Normalize(actor, false)
	if err != nil {
		return result, err
	}
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		plan, err := ReadMemberHandoverTx(ctx, tx, actor, projectID, input, nil)
		if err == nil {
			result = plan.Preview
		}
		return err
	})
	return result, err
}

// The source may already be suspended. Both identities must still belong to this project.
func handoverMembers(ctx context.Context, tx *sql.Tx, tenantID, projectID string, input workitemmodel.MemberHandoverInput) (string, error) {
	var role string
	err := tx.QueryRowContext(ctx, `SELECT dest.role FROM project_members dest
		JOIN tenant_members m ON (m.tenant_id,m.id)=(dest.tenant_id,dest.member_id)
		JOIN users u ON u.id=m.user_id
		WHERE (dest.tenant_id,dest.project_id,dest.member_id)=($1,$2,$4)
		AND m.kind='human' AND m.disabled_at IS NULL AND m.left_at IS NULL AND u.status='active'
		AND EXISTS (SELECT 1 FROM project_members src
			JOIN tenant_members prev ON (prev.tenant_id,prev.id)=(src.tenant_id,src.member_id)
			WHERE (src.tenant_id,src.project_id,src.member_id)=($1,$2,$3) AND prev.kind='human')`,
		tenantID, projectID, input.MemberID, input.SuccessorID).Scan(&role)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errs.Invalid("handover_member_unavailable", "请选择项目中的普通成员，接收成员须为在用成员")
	}
	return role, err
}

// Start at the three member indexes. Workers restrict each branch to the leased group.
const handoverCandidatesSQL = `WITH candidates AS MATERIALIZED (
	SELECT record_id, bool_or(assigned) AS assigned,
		array_agg(role_id) FILTER (WHERE role_id IS NOT NULL) AS roles,
		array_agg(node_id) FILTER (WHERE node_id IS NOT NULL) AS nodes
	FROM (
		SELECT record_id,true AS assigned,NULL::text AS role_id,NULL::text AS node_id
		FROM record_assignees WHERE (tenant_id,project_id,member_id)=($1,$2,$3) AND $9
		UNION ALL
		SELECT record_id,false,role_id,NULL FROM record_role_assignments
		WHERE (tenant_id,project_id,member_id)=($1,$2,$3) AND $10
		UNION ALL
		SELECT record_id,false,NULL,node_id FROM record_node_assignees
		WHERE (tenant_id,project_id,member_id)=($1,$2,$3) AND ($10 OR $11)
	) choices `

const handoverGroupFilterSQL = `WHERE record_id=ANY($13::uuid[]) `

const handoverItemsSQL = `GROUP BY record_id
)
SELECT r.id::text, r.revision, r.archived_at IS NOT NULL, r.terminated_at IS NOT NULL, r.frozen_at IS NOT NULL,
	c.assigned, c.roles IS NOT NULL,
	(c.roles IS NOT NULL AND $10 AND EXISTS (
		SELECT 1 FROM record_role_assignments a WHERE (a.tenant_id,a.project_id,a.record_id)=($1,$2,r.id)
		AND (COALESCE(r.inactive_role_ids,'[]'::jsonb) ? a.role_id OR NOT EXISTS (
			SELECT 1 FROM jsonb_array_elements(COALESCE(NULLIF(flow.snapshot->'roles','null'::jsonb),'[]'::jsonb)) d(role_def)
			WHERE d.role_def->>'id'=a.role_id)))),
	(c.assigned AND EXISTS (
		SELECT 1 FROM record_assignees a
		WHERE (a.tenant_id,a.project_id,a.record_id)=($1,$2,r.id) AND a.member_id<>$3
		AND NOT EXISTS (SELECT 1 FROM project_members pm JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
			WHERE (pm.tenant_id,pm.project_id,pm.member_id)=($1,$2,a.member_id) AND m.disabled_at IS NULL))),
	(c.roles IS NOT NULL AND $10 AND EXISTS (
		SELECT 1 FROM record_role_assignments a
		WHERE (a.tenant_id,a.project_id,a.record_id)=($1,$2,r.id) AND a.member_id<>$3
		AND NOT EXISTS (SELECT 1 FROM project_members pm JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
			WHERE (pm.tenant_id,pm.project_id,pm.member_id)=($1,$2,a.member_id) AND m.disabled_at IS NULL))),
	(true AND `

const handoverNodesSQL = `), owners.nodes
FROM candidates c
JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,$2,c.record_id)
JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.type_id,flow.config_revision,flow.flow_key)
	=(r.tenant_id,r.project_id,r.type_id,r.flow_config_revision,r.flow_key)
LEFT JOIN LATERAL (
	SELECT json_agg(json_build_object(
		'id',n.def->>'id','mode',COALESCE(n.def->>'assigneeMode',''),'automatic',COALESCE(n.def->>'completion'='automatic',false),
		'state',COALESCE(attempt.snapshot->>'state',''),'attempt',COALESCE(attempt.attempt,0),'chosen',choice.chosen,
		'sourceRole',choice.source_role,'successorRole',EXISTS (
			SELECT 1 FROM record_role_assignments dest
			WHERE (dest.tenant_id,dest.project_id,dest.record_id,dest.member_id)=($1,$2,r.id,$4)
			AND (n.def->'roleIds') ? dest.role_id),
		'otherOwner',COALESCE(peers.eligible,false),'ineligiblePeer',COALESCE(peers.ineligible,false)
	) ORDER BY n.def->>'id' COLLATE "C") AS nodes
	FROM jsonb_array_elements(COALESCE(NULLIF(flow.snapshot#>'{nodeFlow,nodes}','null'::jsonb),'[]'::jsonb)) n(def)
	CROSS JOIN LATERAL (
		SELECT COALESCE(n.def->>'id'=ANY(c.nodes) AND EXISTS (
			SELECT 1 FROM record_node_assignees a
			WHERE (a.tenant_id,a.project_id,a.record_id,a.type_id,a.flow_config_revision,a.flow_key,a.node_id,a.member_id)
				=($1,$2,r.id,r.type_id,r.flow_config_revision,r.flow_key,n.def->>'id',$3)),false) AS chosen,
			COALESCE((n.def->'roleIds') ?| c.roles,false) AS source_role
	) choice
	LEFT JOIN record_node_attempts attempt ON (attempt.tenant_id,attempt.project_id,attempt.record_id,attempt.current_node_id)
		=($1,$2,r.id,n.def->>'id')
	LEFT JOIN LATERAL (
		SELECT bool_or(peer.eligible AND peer.in_scope) AS eligible,
			bool_or(NOT peer.eligible OR NOT (peer.in_scope OR peer.gains_role)) AS ineligible FROM (
			SELECT (COALESCE(NULLIF(n.def->>'assigneeMode',''),'role_linked')<>'role_scope' OR EXISTS (
					SELECT 1 FROM record_role_assignments roster
					WHERE (roster.tenant_id,roster.project_id,roster.record_id,roster.member_id)=($1,$2,r.id,pm.member_id)
					AND (n.def->'roleIds') ? roster.role_id)) AS in_scope,
				(pm.member_id=$4 AND $10 AND choice.source_role) AS gains_role,
				(pm.role IN ('admin','editor') AND m.disabled_at IS NULL
				AND (m.user_id IS NULL OR u.status='active') AND `

const handoverPeersSQL = `) AS eligible
			FROM (
				SELECT other.member_id FROM record_node_assignees other
				WHERE choice.chosen AND (other.tenant_id,other.project_id,other.record_id,other.type_id,
					other.flow_config_revision,other.flow_key,other.node_id)
					=($1,$2,r.id,r.type_id,r.flow_config_revision,r.flow_key,n.def->>'id')
				UNION ALL
				SELECT a.member_id FROM record_role_assignments a
				WHERE $10 AND choice.source_role AND COALESCE(NULLIF(n.def->>'assigneeMode',''),'role_linked')='role_linked'
					AND (a.tenant_id,a.project_id,a.record_id)=($1,$2,r.id) AND (n.def->'roleIds') ? a.role_id
					AND NOT COALESCE(r.inactive_role_ids ? a.role_id,false)
			) edge
			JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=($1,$2,edge.member_id)
			JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
			LEFT JOIN users u ON u.id=m.user_id
			WHERE edge.member_id<>$3
		) peer
	) peers ON true
	WHERE (c.nodes IS NOT NULL OR c.roles IS NOT NULL)
		AND r.status IS DISTINCT FROM flow.snapshot#>>'{nodeFlow,completedStatusId}'
		AND (choice.chosen OR ($10 AND choice.source_role AND COALESCE(NULLIF(n.def->>'assigneeMode',''),'role_linked')='role_linked'))
		AND attempt.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true'
		AND COALESCE(attempt.snapshot->>'state','') NOT IN ('completed','skipped')
) owners ON true
WHERE r.deleted_at IS NULL AND (cardinality($8::text[])=0 OR r.type_id=ANY($8))
ORDER BY r.id`

// Preview, queue admission and each group use the same authorization and pinned choices.
func ReadMemberHandoverTx(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string,
	input workitemmodel.MemberHandoverInput, ids []string,
) (*workitemquery.MemberHandoverPlan, error) {
	revision, callerRole, err := authzread.ProjectRoleAccess(ctx, tx, actor.Subject, projectID, false)
	if err != nil {
		return nil, err
	}
	if callerRole != "admin" {
		return nil, errs.Forbidden("project_admin_required", "需要项目管理员权限")
	}
	human, err := authzread.IsHumanMemberTx(ctx, tx, actor.Subject)
	if err != nil {
		return nil, err
	}
	if !human {
		return nil, errs.Forbidden("agent_token_read_only", "智能体成员令牌仅可用于获准的读取操作")
	}
	role, err := handoverMembers(ctx, tx, actor.TenantID(), projectID, input)
	if err != nil {
		return nil, err
	}
	plan, err := workitemquery.NewMemberHandoverPlan(actor, projectID, revision, role, input)
	if err != nil {
		return nil, err
	}
	visible := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(5), authzsql.Param(6), authzsql.NotDeleted)
	successor := authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(4), authzsql.Param(7), authzsql.NotDeleted)
	peer := authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("pm.member_id"), authzsql.Ref("pm.role='admin'"), authzsql.NotDeleted)
	args := []any{actor.TenantID(), projectID, input.MemberID, input.SuccessorID, actor.MemberID(), callerRole == "admin", role == "admin",
		sliceOrEmpty(input.TypeIDs), slices.Contains(input.Kinds, workitemmodel.HandoverAssignee),
		slices.Contains(input.Kinds, workitemmodel.HandoverRoles), slices.Contains(input.Kinds, workitemmodel.HandoverNodeOwners),
		role == "admin" || role == "editor"}
	var rows *sql.Rows
	if ids != nil {
		args = append(args, ids)
		rows, err = tx.QueryContext(ctx, handoverCandidatesSQL+handoverGroupFilterSQL+handoverItemsSQL+visible+
			`), (owners.nodes IS NOT NULL AND $12::boolean AND `+successor+handoverNodesSQL+peer+handoverPeersSQL, args...)
	} else {
		rows, err = tx.QueryContext(ctx, handoverCandidatesSQL+handoverItemsSQL+visible+
			`), (owners.nodes IS NOT NULL AND $12::boolean AND `+successor+handoverNodesSQL+peer+handoverPeersSQL, args...)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var item workitemmodel.HandoverItem
		var nodes []byte
		if err := rows.Scan(&item.ID, &item.Revision, &item.Archived, &item.Terminated, &item.Frozen,
			&item.Assigned, &item.HasRole, &item.InvalidRole, &item.InactiveAssignee, &item.InactiveRoleMember,
			&item.Visible, &item.CanOwnNode, &nodes); err != nil {
			return nil, err
		}
		if len(nodes) != 0 {
			if err := json.Unmarshal(nodes, &item.Nodes); err != nil {
				return nil, err
			}
		}
		if err := plan.Add(item); err != nil {
			return nil, err
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return plan, plan.Finish()
}
