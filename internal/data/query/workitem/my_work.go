package workitem

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

type myWorkPosition struct {
	Scope     string `json:"scope"`
	ProjectID string `json:"project"`
	RecordID  string `json:"record"`
	DueDate   string `json:"due,omitempty"`
}

func (p myWorkPosition) cursor() (string, error) {
	raw, err := json.Marshal(p)
	return base64.RawURLEncoding.EncodeToString(raw), err
}

func readMyWorkPosition(actor workitemmodel.Actor, input workitemmodel.MyWorkQuery) (myWorkPosition, error) {
	cursor := input.Cursor
	input.Cursor, input.Limit = "", 0
	raw, err := json.Marshal([]any{"my_work", actor.TenantID(), actor.MemberID(), input})
	if err != nil {
		return myWorkPosition{}, err
	}
	scope := recordQueryChecksum(raw)
	if cursor == "" {
		return myWorkPosition{Scope: scope}, nil
	}
	invalid := errs.Invalid("invalid_cursor", "待办分页标识无效")
	if len(cursor) > 512 {
		return myWorkPosition{}, invalid
	}
	var p myWorkPosition
	data, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil || json.Unmarshal(data, &p) != nil || p.Scope != scope ||
		!validate.ConfigIdentifier(p.ProjectID) || !workitemmodel.ValidWorkItemID(p.RecordID) ||
		(!input.ByDueDate && p.DueDate != "") || !validate.ValidScheduleDate(p.DueDate) {
		return myWorkPosition{}, invalid
	}
	if canonical, err := p.cursor(); err != nil || canonical != cursor {
		return myWorkPosition{}, invalid
	}
	return p, nil
}

type myWorkEntry struct {
	projectID, recordID string
	after               bool
	dueDate             string
	reasons             []workitemmodel.MyWorkReason
}

func (e myWorkEntry) nodeKey(nodeID string) workitemtx.MyWorkNodeKey {
	return workitemtx.MyWorkNodeKey{ProjectID: e.projectID, RecordID: e.recordID, NodeID: nodeID}
}

func (s *projectReader) MyWork(ctx context.Context, actor workitemmodel.Actor, input workitemmodel.MyWorkQuery) (workitemmodel.MyWorkPage, error) {
	input, err := input.Normalize(actor)
	if err != nil {
		return workitemmodel.MyWorkPage{}, err
	}
	position, err := readMyWorkPosition(actor, input)
	if err != nil {
		return workitemmodel.MyWorkPage{}, err
	}
	var page workitemmodel.MyWorkPage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		// Avoid compiling the correlated visibility predicates for an interactive read.
		if _, err := tx.ExecContext(ctx, `SET LOCAL jit = off`); err != nil {
			return err
		}
		entries, keys, err := myWorkEntries(ctx, tx, actor, input, position)
		if err != nil {
			return err
		}
		access := s.myWork(tx, actor)
		dates, err := access.NodeDates(ctx, keys)
		if err != nil {
			return err
		}
		page, err = myWorkPage(entries, dates, input, position)
		if err != nil {
			return err
		}
		return access.Records(ctx, page.Items)
	})
	if err != nil {
		return workitemmodel.MyWorkPage{}, err
	}
	return page, nil
}

// Preserve the database's project collation for ties and cursor comparisons.
func myWorkPage(entries []myWorkEntry, dates map[workitemtx.MyWorkNodeKey]string, input workitemmodel.MyWorkQuery, pos myWorkPosition) (workitemmodel.MyWorkPage, error) {
	var page workitemmodel.MyWorkPage
	if input.Cursor == "" {
		page.Summary = &workitemmodel.MyWorkSummary{}
	}
	matches := entries[:0]
	for _, entry := range entries {
		for i, reason := range entry.reasons {
			if reason.Kind == workitemmodel.MyWorkReasonNode {
				if due := dates[entry.nodeKey(reason.NodeID)]; due != "" {
					entry.reasons[i].DueDate = due
				}
			}
		}
		entry.reasons, entry.dueDate = input.FilterReasons(entry.reasons, page.Summary)
		if len(entry.reasons) == 0 {
			continue
		}
		if input.Cursor != "" {
			order := 0
			if input.ByDueDate {
				order = workitemmodel.CompareMyWorkDates(entry.dueDate, pos.DueDate)
			}
			if order < 0 || (order == 0 && !entry.after) {
				continue
			}
		}
		matches = append(matches, entry)
	}
	if input.ByDueDate {
		slices.SortStableFunc(matches, func(a, b myWorkEntry) int {
			return workitemmodel.CompareMyWorkDates(a.dueDate, b.dueDate)
		})
		if input.Cursor == "" {
			for _, entry := range matches {
				n := len(page.DueDates)
				if n == 0 || page.DueDates[n-1].DueDate != entry.dueDate {
					page.DueDates = append(page.DueDates, workitemmodel.MyWorkDueDate{DueDate: entry.dueDate, Count: 1})
				} else {
					page.DueDates[n-1].Count++
				}
			}
		}
	}
	page.Items = make([]workitemmodel.MyWorkItem, min(input.Limit, len(matches)))
	for i := range page.Items {
		item, entry := &page.Items[i], matches[i]
		item.Project.ID, item.Record.ID = entry.projectID, entry.recordID
		item.DueDate, item.Reasons = entry.dueDate, entry.reasons
	}
	if len(matches) > input.Limit {
		last := matches[input.Limit-1]
		pos.ProjectID, pos.RecordID = last.projectID, last.recordID
		if input.ByDueDate {
			pos.DueDate = last.dueDate
		}
		cursor, err := pos.cursor()
		if err != nil {
			return workitemmodel.MyWorkPage{}, err
		}
		page.NextCursor = cursor
	}
	return page, nil
}

// Start with the three member indexes. Do not expand the tenant's node ledger.
const myWorkCandidatesSQL = `WITH candidates AS MATERIALIZED (
	SELECT project_id, record_id, bool_or(assigned) AS as_assignee,
		array_agg(role_id) FILTER (WHERE role_id IS NOT NULL) AS role_ids,
		array_agg(node_id) FILTER (WHERE node_id IS NOT NULL) AS node_ids
	FROM (
		SELECT project_id, record_id, true AS assigned, NULL::text AS role_id, NULL::text AS node_id
		FROM record_assignees WHERE tenant_id=$1 AND member_id=$2
		UNION ALL
		SELECT project_id, record_id, false, NULL, node_id FROM record_node_assignees WHERE tenant_id=$1 AND member_id=$2
		UNION ALL
		SELECT project_id, record_id, false, role_id, NULL FROM record_role_assignments WHERE tenant_id=$1 AND member_id=$2
	) assignments
	WHERE (cardinality($4::text[])=0 OR project_id=ANY($4))
		AND ($8::boolean OR $7::uuid IS NULL OR (project_id,record_id)>($6::text,$7::uuid))
	GROUP BY project_id, record_id
)
SELECT r.project_id, r.id, ($7::uuid IS NULL OR (r.project_id,r.id)>($6::text,$7)),
	c.as_assignee, r.frozen_at IS NOT NULL, COALESCE(to_char(r.planned_due_date,'YYYY-MM-DD'),''),
	COALESCE(node.node_id,''), node.definition->>'name', node.definition->>'completion',
	node.definition->>'assigneeMode', node.definition->'roleIds', node.votes,
	CASE WHEN node.node_id IS NOT NULL THEN array_to_json(c.role_ids) END, COALESCE(node.explicit, false),
	peers.assignments, submission.state, submission.diagnostic_code,
	COALESCE(r.created_by_member_id=$2,false), policy.rule,
	(policy.rule->'groupIds' IS NOT NULL AND `

// Only votes can make the current eligibility of a peer affect the caller's state.
const myWorkNodesSQL = `)
	FROM candidates c
	JOIN records r ON (r.tenant_id,r.project_id,r.id)=($1,c.project_id,c.record_id)
	JOIN active_projects p ON (p.tenant_id,p.id)=(r.tenant_id,r.project_id)
	JOIN project_members member ON (member.tenant_id,member.project_id,member.member_id)=(r.tenant_id,r.project_id,$2)
	JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
	JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
		=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
	LEFT JOIN LATERAL (
		SELECT a.node_id, a.attempt, a.snapshot->'votes' AS votes, n.definition,
			(a.node_id=ANY(c.node_ids) AND EXISTS (
				SELECT 1 FROM record_node_assignees chosen
				WHERE (chosen.tenant_id,chosen.project_id,chosen.record_id,chosen.type_id,chosen.flow_config_revision,chosen.flow_key)
					=(r.tenant_id,r.project_id,r.id,r.type_id,r.flow_config_revision,r.flow_key)
					AND (chosen.node_id,chosen.member_id)=(a.node_id,$2))) AS explicit
		FROM record_node_attempts a
		JOIN LATERAL jsonb_array_elements(flow.snapshot#>'{nodeFlow,nodes}') n(definition)
			ON n.definition->>'id'=a.current_node_id
		WHERE (c.role_ids IS NOT NULL OR c.node_ids IS NOT NULL)
			AND (a.node_id=ANY(c.node_ids) OR (n.definition->'roleIds') ?| c.role_ids)
			AND r.terminated_at IS NULL AND r.status IS DISTINCT FROM (flow.snapshot#>>'{nodeFlow,completedStatusId}')
			AND (a.tenant_id,a.project_id,a.record_id)=(r.tenant_id,r.project_id,r.id)
			AND a.current_node_id IS NOT NULL AND a.snapshot->>'state'='active'
			AND a.snapshot->>'archivedByWorkflowMigration' IS DISTINCT FROM 'true'
			AND (member.role='admin' OR (member.role='editor' AND NOT ` + workitemtx.NodeRequiresAdministratorSQL + `))
		-- Keep the active attempt lookup keyed by the candidate even on large projects.
		OFFSET 0
	) node ON true
	CROSS JOIN LATERAL (SELECT CASE WHEN node.node_id IS NOT NULL AND member.role<>'admin'
		THEN kind.action_policy->'transition' END AS rule) policy
	LEFT JOIN LATERAL (
		SELECT intent.state, intent.diagnostic_code
		FROM record_node_intent_items item
		JOIN record_node_intents intent ON (intent.tenant_id,intent.project_id,intent.id)=(item.tenant_id,item.project_id,item.intent_id)
		WHERE node.node_id IS NOT NULL
			AND (item.tenant_id,item.project_id,item.record_id,item.node_id,item.attempt)=(r.tenant_id,r.project_id,r.id,node.node_id,node.attempt)
			AND intent.actor_member_id=$2
		ORDER BY intent.accepted_at DESC, intent.id DESC LIMIT 1
	) submission ON node.node_id IS NOT NULL
	LEFT JOIN LATERAL (
		SELECT json_agg(json_build_array(edge.role_id, edge.member_id)) AS assignments
		FROM (
			SELECT a.role_id, a.member_id FROM record_role_assignments a
			WHERE (a.tenant_id,a.project_id,a.record_id)=(r.tenant_id,r.project_id,r.id)
			UNION ALL
			SELECT '', a.member_id FROM record_node_assignees a
			WHERE (a.tenant_id,a.project_id,a.record_id,a.type_id,a.flow_config_revision,a.flow_key,a.node_id)
				=(r.tenant_id,r.project_id,r.id,r.type_id,r.flow_config_revision,r.flow_key,node.node_id)
		) edge
		JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=(r.tenant_id,r.project_id,edge.member_id)
		JOIN tenant_members m ON (m.tenant_id,m.id)=(pm.tenant_id,pm.member_id)
		WHERE jsonb_array_length(NULLIF(node.votes,'null'::jsonb))>0 AND edge.member_id<>$2
			AND pm.role IN ('admin','editor') AND m.disabled_at IS NULL
			AND (edge.role_id<>'' OR `

const myWorkVisibleSQL = `)
	) peers ON true
	WHERE (cardinality($5::text[])=0 OR r.type_id=ANY($5))
		AND ($3::boolean OR (r.terminated_at IS NULL AND NOT EXISTS (
			SELECT 1 FROM jsonb_array_elements(flow.snapshot->'statuses') status(definition)
			WHERE status.definition->>'id'=r.status AND status.definition->>'category'='done')))
		AND ` + tenantMemberActiveSQL + ` AND `

func myWorkEntries(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, input workitemmodel.MyWorkQuery, pos myWorkPosition) ([]myWorkEntry, []workitemtx.MyWorkNodeKey, error) {
	group := authzsql.ActivePermissionGroup(authzsql.Ref("r.tenant_id"), authzsql.Ref("r.project_id"), authzsql.Param(2),
		authzsql.ActionGroupIDs(authzsql.RuleColumn(authzsql.Table("policy"), "rule")))
	peer := authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("pm.member_id"), authzsql.Ref("pm.role='admin'"), authzsql.NotDeleted)
	active := authzsql.RecordLifecycle(authzsql.Table("r"), authzsql.Active)
	visible := authzsql.TypeVisible(authzsql.Table("r"), authzsql.Table("kind"), authzsql.Param(2))
	rows, err := tx.QueryContext(ctx, myWorkCandidatesSQL+group+myWorkNodesSQL+peer+myWorkVisibleSQL+active+
		` AND (member.role='admin' OR `+visible+`) ORDER BY r.project_id, r.id`,
		actor.TenantID(), actor.MemberID(), input.IncludeCompleted, sliceOrEmpty(input.ProjectIDs), sliceOrEmpty(input.TypeIDs),
		pos.ProjectID, sql.NullString{String: pos.RecordID, Valid: pos.RecordID != ""}, input.ByDueDate)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	var entries []myWorkEntry
	var keys []workitemtx.MyWorkNodeKey
	for rows.Next() {
		var projectID, recordID, due string
		var after, assigned, frozen bool
		var node myWorkNode
		if err := rows.Scan(&projectID, &recordID, &after, &assigned, &frozen, &due,
			&node.id, &node.name, &node.completion, &node.mode, &node.roleIDs, &node.votes,
			&node.callerRoles, &node.explicit, &node.peers,
			&node.state, &node.diagnostic, &node.creator, &node.rule, &node.group); err != nil {
			return nil, nil, err
		}
		if len(entries) == 0 || entries[len(entries)-1].projectID != projectID || entries[len(entries)-1].recordID != recordID {
			entry := myWorkEntry{projectID: projectID, recordID: recordID, after: after}
			if assigned {
				entry.reasons = append(entry.reasons, workitemmodel.MyWorkAssignment(due, frozen))
			}
			entries = append(entries, entry)
		}
		if node.id == "" {
			continue
		}
		state, err := node.handlingState(actor.MemberID(), assigned, frozen)
		if err != nil {
			return nil, nil, err
		}
		if state != "" {
			entry := &entries[len(entries)-1]
			keys = append(keys, entry.nodeKey(node.id))
			entry.reasons = append(entry.reasons, workitemmodel.MyWorkReason{
				Kind: workitemmodel.MyWorkReasonNode, NodeID: node.id, NodeName: node.name.String, HandlingState: state, DueDate: due,
			})
		}
	}
	return entries, keys, rows.Err()
}

type myWorkNode struct {
	id                       string
	name, completion, mode   sql.NullString
	roleIDs, votes, rule     []byte
	callerRoles, peers       []byte
	state, diagnostic        sql.NullString
	creator, group, explicit bool
}

func (n myWorkNode) handlingState(memberID string, assigned, frozen bool) (string, error) {
	var callerRoles []string
	if len(n.callerRoles) != 0 {
		if err := json.Unmarshal(n.callerRoles, &callerRoles); err != nil {
			return "", err
		}
	}
	roles := make(map[string][]string, len(callerRoles))
	for _, role := range callerRoles {
		roles[role] = []string{memberID}
	}
	editors := []string{memberID}
	var explicit []string
	if n.explicit {
		explicit = append(explicit, memberID)
	}
	var peers [][2]string
	if len(n.peers) != 0 {
		if err := json.Unmarshal(n.peers, &peers); err != nil {
			return "", err
		}
	}
	for _, edge := range peers {
		role, id := edge[0], edge[1]
		editors = append(editors, id)
		if role == "" {
			explicit = append(explicit, id)
		} else {
			roles[role] = append(roles[role], id)
		}
	}
	if len(n.rule) != 0 && !n.group {
		var rule *configmodel.WorkItemActionRule
		if err := json.Unmarshal(n.rule, &rule); err != nil {
			return "", err
		}
		if !workitemmodel.MemberActionGranted(rule, memberID, true, n.creator, assigned, roles) {
			return "", nil
		}
	}
	node := configmodel.ProjectWorkflowNode{ID: n.id, Completion: n.completion.String, AssigneeMode: n.mode.String}
	if len(n.roleIDs) != 0 {
		if err := json.Unmarshal(n.roleIDs, &node.RoleIDs); err != nil {
			return "", err
		}
	}
	eligible := workitemmodel.RecordNodeAssigneesFromEditors(roles, node, explicit, editors)
	attempt := configmodel.RecordNodeAttempt{NodeID: n.id, State: workitemmodel.NodeActive}
	if len(n.votes) != 0 {
		if err := json.Unmarshal(n.votes, &attempt.Votes); err != nil {
			return "", err
		}
	}
	return workitemmodel.RecordNodeHandlingState(attempt, node, memberID, eligible, roles, frozen, n.state.String, n.diagnostic.String), nil
}
