package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"ones.local/backend/internal/authzsql"
)

const recordNodePersonalPlanUpdated = "work_item.node_personal_plan_updated"

// NodePersonalPlanRevision compares the planning facts visible to this caller.
type NodePersonalPlanRevision string

func (revision NodePersonalPlanRevision) Valid() bool {
	return WorkItemRevision(revision).Valid()
}

type RecordNodePersonalPlan struct {
	Mode             string                   `json:"mode"`
	ConfiguredMode   string                   `json:"configuredMode"`
	RecordRevision   WorkItemRevision         `json:"recordRevision"`
	Revision         NodePersonalPlanRevision `json:"revision"`
	Summary          *Schedule                `json:"summary,omitempty"`
	OwnSchedule      *Schedule                `json:"ownSchedule,omitempty"`
	Dynamic          *RecordNodeDynamicPlan   `json:"dynamic,omitempty"`
	CanEditOwn       bool                     `json:"canEditOwn"`
	CanChangeMode    bool                     `json:"canChangeMode"`
	ContributorCount int                      `json:"contributorCount"`
}

type UpdateRecordNodePersonalPlanInput struct {
	RecordRevision WorkItemRevision         `json:"recordRevision"`
	Revision       NodePersonalPlanRevision `json:"revision"`
	Mode           string                   `json:"mode,omitempty"`
	Schedule       *Schedule                `json:"schedule,omitempty"`
	ScheduleSet    bool                     `json:"-"`
}

func (s *Store) GetRecordNodePersonalPlan(ctx context.Context, actor Principal, projectID, recordID, nodeID string) (RecordNodePersonalPlan, error) {
	if !configIdentifier.MatchString(nodeID) {
		return RecordNodePersonalPlan{}, invalid("invalid_node_personal_plan", "请选择有效的流程节点")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordNodePersonalPlan{}, err
	}
	defer tx.Rollback()
	access, revision, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "record_node_personal_plan.read")
	if err != nil {
		return RecordNodePersonalPlan{}, err
	}
	if revision == 0 {
		return RecordNodePersonalPlan{}, conflict("project_unpublished", "项目尚未发布工作项配置")
	}
	scope, err := loadRecordNodePersonalPlanScope(ctx, access, recordID, nodeID)
	if err != nil {
		return RecordNodePersonalPlan{}, err
	}
	plan, err := scope.project(ctx, access, recordID, nodeID)
	if err != nil {
		return RecordNodePersonalPlan{}, err
	}
	return plan, tx.Commit()
}

func (s *Store) UpdateRecordNodePersonalPlan(ctx context.Context, actor Principal, projectID, recordID, nodeID string,
	input UpdateRecordNodePersonalPlanInput) (RecordNodePersonalPlan, error) {
	if actor.IsApplication() {
		return RecordNodePersonalPlan{}, applicationOperationForbidden()
	}
	modeChange := input.Mode != ""
	if !configIdentifier.MatchString(nodeID) || !input.RecordRevision.Valid() || !input.Revision.Valid() ||
		modeChange == input.ScheduleSet || (!input.ScheduleSet && input.Schedule != nil) ||
		(modeChange && input.Mode != NodeScheduleModeNodeTotal && input.Mode != NodeScheduleModePerPerson && input.Mode != NodeScheduleModeDynamic) {
		return RecordNodePersonalPlan{}, invalid("invalid_node_personal_plan", "请提供有效修订号，并选择修改排期方式或个人排期")
	}
	schedule, err := normalizeSchedule(input.Schedule)
	if err != nil {
		return RecordNodePersonalPlan{}, err
	}
	if input.Schedule != nil && schedule == nil {
		return RecordNodePersonalPlan{}, invalid("invalid_node_personal_plan", "个人排期须填写日期或预计工时，清空时提交空值")
	}
	var result RecordNodePersonalPlan
	err = s.writeProjectWithTenantGuard(ctx, actor, projectID, "", true, func(tx *sql.Tx, _ int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		scope, err := loadRecordNodePersonalPlanScope(ctx, access, recordID, nodeID)
		if err != nil {
			return err
		}
		if (modeChange && !scope.plan.CanChangeMode) || (!modeChange && !scope.plan.CanEditOwn) {
			return &Error{Code: "node_personal_plan_edit_forbidden", Message: "当前成员或节点状态不能修改此排期", Status: 403}
		}
		if scope.plan.RecordRevision != input.RecordRevision {
			return conflict("stale_revision", "工作项已更新，请刷新后重试")
		}
		plan, err := scope.project(ctx, access, recordID, nodeID)
		if err != nil {
			return err
		}
		if plan.Revision != input.Revision {
			return conflict("stale_node_personal_plan_revision", "节点个人排期已更新，请刷新后重试")
		}
		if (modeChange && plan.Mode == input.Mode) || (!modeChange && plan.OwnSchedule.equal(schedule)) {
			result = plan
			return nil
		}
		kind := "schedule"
		if modeChange {
			kind = "mode"
			scope.plan.Mode = input.Mode
			scope.modeChanges++
		} else {
			scope.ownScheduleChanges++
		}
		scope.ledgerRevision++
		if err := insertRecordNodePersonalPlanRevision(ctx, access, recordID, nodeID, scope.ledgerRevision, scope.plan.Mode, kind, schedule); err != nil {
			return err
		}
		if err := appendEvent(ctx, tx, actor, projectID, recordNodePersonalPlanUpdated,
			eventResource{Type: "work_item_node_personal_plan", ID: recordID, Revision: scope.ledgerRevision},
			map[string]any{"nodeId": nodeID, "personalPlanRevision": scope.ledgerRevision, "recordRevision": scope.recordRevision}); err != nil {
			return err
		}
		scope.plan.CanEditOwn = scope.plan.Mode == NodeScheduleModePerPerson && slices.Contains(scope.owners, actor.MemberID)
		result, err = scope.project(ctx, access, recordID, nodeID)
		return err
	})
	if err != nil {
		return RecordNodePersonalPlan{}, err
	}
	return result, nil
}

type recordNodePersonalPlanScope struct {
	plan               RecordNodePersonalPlan
	owners             []string
	recordRevision     int64
	ledgerRevision     int64
	modeChanges        int64
	ownScheduleChanges int64
}

func (scope recordNodePersonalPlanScope) project(ctx context.Context, access recordAccess, recordID, nodeID string) (RecordNodePersonalPlan, error) {
	plan, err := projectRecordNodePersonalPlan(ctx, access, recordID, nodeID, scope.plan, scope.owners)
	if err != nil {
		return RecordNodePersonalPlan{}, err
	}
	// RecordRevision already binds the caller and work item. Only mode history,
	// the caller's own writes and the visible projection contribute to this token.
	encoded, err := json.Marshal(struct {
		Domain, NodeID                  string
		ModeChanges, OwnScheduleChanges int64
		Plan                            RecordNodePersonalPlan
	}{"work-item-node-personal-plan-v1", nodeID, scope.modeChanges, scope.ownScheduleChanges, plan})
	if err != nil {
		return RecordNodePersonalPlan{}, err
	}
	digest := sha256.Sum256(encoded)
	plan.Revision = NodePersonalPlanRevision(hex.EncodeToString(digest[:]))
	return plan, nil
}

type recordManualNodeAccess struct {
	record   Record
	flow     *recordFlowSnapshot
	node     ProjectWorkflowNode
	eligible map[string]bool
}

// Personal plans and actual-time registration use the same current assignees
// and restricted-node boundary. The personal schedule itself is read separately.
func loadRecordManualNodeAccess(ctx context.Context, access recordAccess, recordID, nodeID string, includeArchived bool) (recordManualNodeAccess, error) {
	var result recordManualNodeAccess
	if err := access.requireRecordVisibility(ctx, recordID, !includeArchived); err != nil {
		return result, err
	}
	tx, tenantID, projectID := access.tx, access.actor.TenantID, access.projectID
	record, err := lookupRecord(ctx, tx, tenantID, projectID, recordID, includeArchived)
	if err != nil {
		return result, err
	}
	flow, err := recordNodeFlow(ctx, tx, tenantID, projectID, recordID)
	if err != nil {
		return result, err
	}
	if flow == nil || flow.NodeFlow == nil {
		return result, missing("record_node_flow_not_found", "当前工作项未使用节点流程")
	}
	index := slices.IndexFunc(flow.NodeFlow.Nodes, func(node ProjectWorkflowNode) bool { return node.ID == nodeID })
	if index < 0 || !recordNodeSupportsPersonalPlan(flow.NodeFlow.Nodes[index]) {
		return result, missing("node_personal_plan_not_found", "当前流程节点没有个人排期")
	}
	node := flow.NodeFlow.Nodes[index]
	var explicit []string
	if effectiveNodeAssigneeMode(node) != NodeAssigneeModeRoleLinked {
		sets, err := loadRecordNodeAssigneeSets(ctx, tx, tenantID, projectID, recordID)
		if err != nil {
			return result, err
		}
		explicit = sets[nodeID]
	}
	eligible, _, err := resolveRecordNodeAssignees(ctx, tx, tenantID, projectID, recordID, record.RoleAssignments, node, explicit)
	if err != nil {
		return result, err
	}
	readable, err := canReadRecordManualNode(ctx, access, record, node, eligible[access.memberID()])
	if err != nil {
		return result, err
	}
	if !readable {
		return result, missing("node_personal_plan_not_found", "当前流程节点没有个人排期")
	}
	return recordManualNodeAccess{record: record, flow: flow, node: node, eligible: eligible}, nil
}

func recordNodeSupportsPersonalPlan(node ProjectWorkflowNode) bool {
	return node.Completion != automaticNodeCompletion && !node.Milestone
}

func canReadRecordManualNode(ctx context.Context, access recordAccess, record Record, node ProjectWorkflowNode, owner bool) (bool, error) {
	if !node.Restricted || owner || access.admin {
		return true, nil
	}
	delegation, err := resolveBusinessLineNodeGrant(ctx, access, record)
	return delegation == businessLineNodeSuperAdmin, err
}

func loadRecordNodePersonalPlanScope(ctx context.Context, access recordAccess, recordID, nodeID string) (recordNodePersonalPlanScope, error) {
	var result recordNodePersonalPlanScope
	scope, err := loadRecordManualNodeAccess(ctx, access, recordID, nodeID, false)
	if err != nil {
		return result, err
	}
	record, flow, node := scope.record, scope.flow, scope.node
	isOwner := scope.eligible[access.memberID()]
	result.owners = slices.Sorted(maps.Keys(scope.eligible))
	result.recordRevision = record.Revision
	result.plan.ConfiguredMode = effectiveNodeScheduleMode(node)
	result.plan.RecordRevision, err = access.workItemRevision(ctx, recordID, authzsql.Active)
	if err != nil {
		return result, err
	}
	ph, err := loadRecordNodePersonalPlanHead(ctx, access, recordID, nodeID, &result)
	if err != nil {
		return result, err
	}
	if !access.actor.IsApplication() && (access.admin || access.projectEditor) && (access.admin || isOwner) &&
		recordNodeAssigneePhaseEditable(node, record, *flow, ph, true) {
		action, err := access.loadRecordActionAccess(ctx, recordID)
		if err != nil {
			return result, err
		}
		result.plan.CanChangeMode, err = action.allows(ctx, access, record, action.policy.Update, access.writing)
		if err != nil {
			return result, err
		}
		result.plan.CanEditOwn = result.plan.CanChangeMode && isOwner && result.plan.Mode == NodeScheduleModePerPerson
	}
	return result, nil
}

// A record can leave and later return to the same published workflow. The
// migration revision prevents a prior visit's ledger from becoming current again.
const recordWorkflowEpochForRecordSQL = `COALESCE((SELECT migration.record_revision FROM record_workflow_migrations migration
	WHERE (migration.tenant_id,migration.project_id,migration.record_id)=(r.tenant_id,r.project_id,r.id)
	ORDER BY migration.record_revision DESC LIMIT 1),0)`

const recordNodePersonalPlanFlowMatch = `(p.tenant_id,p.project_id,p.record_id,p.flow_config_revision,p.flow_key)
	= (r.tenant_id,r.project_id,r.id,r.flow_config_revision,r.flow_key)`

const currentRecordNodePersonalPlan = recordNodePersonalPlanFlowMatch + ` AND p.workflow_epoch=` + recordWorkflowEpochForRecordSQL + ` AND p.node_id=$4`

func loadRecordNodePersonalPlanHead(ctx context.Context, access recordAccess, recordID, nodeID string, scope *recordNodePersonalPlanScope) (string, error) {
	var phase string
	err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(head.mode,$5), COALESCE(head.revision,0),
		COALESCE(node.snapshot->>'state',$6), visible.mode_changes, visible.own_schedule_changes
		FROM records r LEFT JOIN LATERAL (
			SELECT mode,revision FROM record_node_personal_plan_revisions p WHERE `+currentRecordNodePersonalPlan+`
			ORDER BY revision DESC LIMIT 1
		) head ON true
		CROSS JOIN LATERAL (
			SELECT count(*) FILTER (WHERE change_kind='mode') AS mode_changes,
				count(*) FILTER (WHERE change_kind='schedule' AND actor_member_id=$7) AS own_schedule_changes
			FROM record_node_personal_plan_revisions p WHERE `+currentRecordNodePersonalPlan+`
		) visible
		LEFT JOIN record_node_attempts node
			ON (node.tenant_id,node.project_id,node.record_id,node.current_node_id)=(r.tenant_id,r.project_id,r.id,$4)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, access.actor.TenantID, access.projectID, recordID, nodeID,
		scope.plan.ConfiguredMode, nodeInactive, access.memberID()).Scan(&scope.plan.Mode, &scope.ledgerRevision, &phase,
		&scope.modeChanges, &scope.ownScheduleChanges)
	if errors.Is(err, sql.ErrNoRows) {
		return "", invisibleRecord()
	}
	return phase, err
}

func projectRecordNodePersonalPlan(ctx context.Context, access recordAccess, recordID, nodeID string, plan RecordNodePersonalPlan,
	owners []string) (RecordNodePersonalPlan, error) {
	plan.Summary, plan.OwnSchedule, plan.Dynamic, plan.ContributorCount = nil, nil, nil, 0
	if plan.Mode == NodeScheduleModeNodeTotal || plan.Mode == NodeScheduleModeDynamic {
		settings, err := loadRecordPlanSettings(ctx, access.tx, access.actor.TenantID, access.projectID, recordID)
		if err != nil {
			return RecordNodePersonalPlan{}, err
		}
		baseline := recordNodePlanBaseline(settings, nodeID)
		plan.Summary = baseline
		if plan.Mode == NodeScheduleModeDynamic {
			var dynamic RecordNodeDynamicPlan
			plan.Summary, plan.OwnSchedule, dynamic, err = projectRecordNodeDynamicPlan(ctx, access, recordID, nodeID, baseline, owners)
			if err != nil {
				return RecordNodePersonalPlan{}, err
			}
			plan.Dynamic = &dynamic
		}
		return plan, nil
	}
	if len(owners) == 0 {
		return plan, nil
	}
	entries, err := loadRecordNodePlanContributions(ctx, access, recordID, nodeID, owners)
	if err != nil {
		return RecordNodePersonalPlan{}, err
	}
	var summary Schedule
	for _, entry := range entries {
		if access.memberID() == entry.memberID {
			plan.OwnSchedule = &entry.schedule
		}
		schedule := entry.schedule
		if schedule.StartDate != "" && (summary.StartDate == "" || schedule.StartDate < summary.StartDate) {
			summary.StartDate = schedule.StartDate
		}
		summary.DueDate = max(summary.DueDate, schedule.DueDate)
		if schedule.EstimateMinutes != nil {
			if summary.EstimateMinutes == nil {
				summary.EstimateMinutes = new(int)
			}
			*summary.EstimateMinutes += *schedule.EstimateMinutes
		}
	}
	if len(entries) != 0 {
		// Two valid partial schedules can supply an inverted pair. Use the envelope of both dates.
		if summary.DueDate != "" && summary.StartDate > summary.DueDate {
			summary.StartDate, summary.DueDate = summary.DueDate, summary.StartDate
		}
		plan.Summary = &summary
		plan.ContributorCount = len(entries)
	}
	return plan, nil
}

func recordNodePlanBaseline(settings RecordPlanSettings, nodeID string) *Schedule {
	for i := range settings.NodeSchedules {
		if settings.NodeSchedules[i].NodeID == nodeID {
			return &settings.NodeSchedules[i].Schedule
		}
	}
	return nil
}

type recordNodePlanContribution struct {
	memberID string
	schedule Schedule
}

func loadRecordNodePlanContributions(ctx context.Context, access recordAccess, recordID, nodeID string, owners []string) ([]recordNodePlanContribution, error) {
	return queryRows(ctx, access.tx, func(row scanner) (recordNodePlanContribution, error) {
		var contribution recordNodePlanContribution
		err := row.Scan(&contribution.memberID, &contribution.schedule.StartDate, &contribution.schedule.DueDate, &contribution.schedule.EstimateMinutes)
		return contribution, err
	}, `SELECT owner.member_id, COALESCE(to_char(latest.start_date,'YYYY-MM-DD'),''),
		COALESCE(to_char(latest.due_date,'YYYY-MM-DD'),''),latest.estimate_minutes
		FROM records r CROSS JOIN unnest($5::text[]) owner(member_id)
		CROSS JOIN LATERAL (
			SELECT start_date,due_date,estimate_minutes FROM record_node_personal_plan_revisions p
			WHERE `+currentRecordNodePersonalPlan+` AND actor_member_id=owner.member_id AND change_kind='schedule'
			ORDER BY revision DESC LIMIT 1
		) latest
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		AND (latest.start_date IS NOT NULL OR latest.due_date IS NOT NULL OR latest.estimate_minutes IS NOT NULL)`,
		access.actor.TenantID, access.projectID, recordID, nodeID, owners)
}

func insertRecordNodePersonalPlanRevision(ctx context.Context, access recordAccess, recordID, nodeID string,
	revision int64, mode, kind string, schedule *Schedule) error {
	tenantID, projectID := access.actor.TenantID, access.projectID
	start, due, estimate := schedule.columns()
	_, err := access.tx.ExecContext(ctx, `INSERT INTO record_node_personal_plan_revisions
		(tenant_id,project_id,record_id,type_id,flow_config_revision,flow_key,workflow_epoch,node_id,
		revision,record_revision,actor_member_id,mode,change_kind,start_date,due_date,estimate_minutes)
		SELECT tenant_id,project_id,id,type_id,flow_config_revision,flow_key,`+recordWorkflowEpochForRecordSQL+`,$4,$5,revision,$6,$7,$8,
		NULLIF($9,'')::date,NULLIF($10,'')::date,$11
		FROM records r WHERE (tenant_id,project_id,id)=($1,$2,$3)`, tenantID, projectID, recordID, nodeID, revision,
		access.actor.MemberID, mode, kind, start, due, estimate)
	return err
}
