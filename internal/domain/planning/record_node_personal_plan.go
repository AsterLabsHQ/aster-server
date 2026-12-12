package planning

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	"ones.local/backend/internal/contracts/planningcontract"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

const (
	recordNodePersonalPlanUpdated = "work_item.node_personal_plan_updated"
	nodeInactiveState             = "inactive"

	recordNodePersonalPlanFlowMatch = `(p.tenant_id,p.project_id,p.record_id,p.flow_config_revision,p.flow_key)
		= (r.tenant_id,r.project_id,r.id,r.flow_config_revision,r.flow_key)`

	currentRecordNodePersonalPlan = recordNodePersonalPlanFlowMatch + ` AND p.workflow_epoch=` + recordWorkflowEpochForRecordSQL + ` AND p.node_id=$4`
)

// GetRecordNodePersonalPlan returns the caller-scoped planning projection and
// optimistic concurrency tokens for a work item's manual workflow node.
func (s *Service) GetRecordNodePersonalPlan(ctx context.Context, actor planningcontract.Actor, projectID, recordID, nodeID string) (planningcontract.RecordNodePersonalPlan, error) {
	ctx = planningcontract.WithWriter(ctx, s.Writer())
	if !configIdentifier.MatchString(nodeID) {
		return planningcontract.RecordNodePersonalPlan{}, errs.Invalid("invalid_node_personal_plan", "请选择有效的流程节点")
	}
	if s.personalPlan.LoadContext == nil {
		return planningcontract.RecordNodePersonalPlan{}, errors.New("planning personal plan collaborator is not configured")
	}
	var result planningcontract.RecordNodePersonalPlan
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		scope, err := loadRecordNodePersonalPlanScopeTx(ctx, tx, s.personalPlan, actor, projectID, recordID, nodeID, false)
		if err != nil {
			return err
		}
		result, err = scope.project(ctx, tx, actor, projectID, recordID, nodeID)
		return err
	})
	if err != nil {
		return planningcontract.RecordNodePersonalPlan{}, err
	}
	return result, nil
}

// UpdateRecordNodePersonalPlan updates either a workflow node's planning mode
// or the caller's own personal schedule in record_node_personal_plan_revisions.
func (s *Service) UpdateRecordNodePersonalPlan(ctx context.Context, actor planningcontract.Actor, projectID, recordID, nodeID string,
	input planningcontract.UpdateRecordNodePersonalPlanInput,
) (planningcontract.RecordNodePersonalPlan, error) {
	ctx = planningcontract.WithWriter(ctx, s.Writer())
	if actor.IsApplication() {
		return planningcontract.RecordNodePersonalPlan{}, applicationOperationForbidden()
	}
	modeChange := input.Mode != ""
	if !configIdentifier.MatchString(nodeID) || !input.RecordRevision.Valid() || !input.Revision.Valid() ||
		modeChange == input.ScheduleSet || (!input.ScheduleSet && input.Schedule != nil) ||
		(modeChange && input.Mode != planningcontract.NodeScheduleModeNodeTotal && input.Mode != planningcontract.NodeScheduleModePerPerson && input.Mode != planningcontract.NodeScheduleModeDynamic) {
		return planningcontract.RecordNodePersonalPlan{}, errs.Invalid("invalid_node_personal_plan", "请提供有效修订号，并选择修改排期方式或个人排期")
	}
	schedule, err := planningcontract.NormalizeSchedule(input.Schedule)
	if err != nil {
		return planningcontract.RecordNodePersonalPlan{}, err
	}
	if input.Schedule != nil && schedule == nil {
		return planningcontract.RecordNodePersonalPlan{}, errs.Invalid("invalid_node_personal_plan", "个人排期须填写日期或预计工时，清空时提交空值")
	}
	if s.personalPlan.LoadContext == nil {
		return planningcontract.RecordNodePersonalPlan{}, errors.New("planning personal plan collaborator is not configured")
	}
	var result planningcontract.RecordNodePersonalPlan
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectoryTx(ctx, tx, actor.TenantID(), false); err != nil {
			return err
		}
		revision, _, err := projectAccessWithRoleTx(ctx, tx, actor, projectID, true)
		if err != nil {
			return err
		}
		if revision == 0 {
			return errs.Conflict("project_unpublished", "项目配置尚未发布")
		}
		scope, err := loadRecordNodePersonalPlanScopeTx(ctx, tx, s.personalPlan, actor, projectID, recordID, nodeID, true)
		if err != nil {
			return err
		}
		if (modeChange && !scope.plan.CanChangeMode) || (!modeChange && !scope.plan.CanEditOwn) {
			return errs.Forbidden("node_personal_plan_edit_forbidden", "当前成员或节点状态不能修改此排期")
		}
		if scope.plan.RecordRevision != input.RecordRevision {
			return errs.Conflict("stale_revision", "工作项已更新，请刷新后重试")
		}
		plan, err := scope.project(ctx, tx, actor, projectID, recordID, nodeID)
		if err != nil {
			return err
		}
		if plan.Revision != input.Revision {
			return errs.Conflict("stale_node_personal_plan_revision", "节点个人排期已更新，请刷新后重试")
		}
		if (modeChange && plan.Mode == input.Mode) || (!modeChange && plan.OwnSchedule.Equal(schedule)) {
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
		if err := insertRecordNodePersonalPlanRevisionTx(ctx, tx, actor, projectID, recordID, nodeID, scope.ledgerRevision, scope.plan.Mode, kind, schedule); err != nil {
			return err
		}
		if err := s.appendProjectEvent(ctx, tx, actor, projectID, recordNodePersonalPlanUpdated,
			"work_item_node_personal_plan", recordID, scope.ledgerRevision,
			map[string]any{"nodeId": nodeID, "personalPlanRevision": scope.ledgerRevision, "recordRevision": scope.recordRevision}); err != nil {
			return err
		}
		scope.plan.CanEditOwn = scope.plan.Mode == planningcontract.NodeScheduleModePerPerson && slices.Contains(scope.owners, actor.MemberID())
		result, err = scope.project(ctx, tx, actor, projectID, recordID, nodeID)
		return err
	})
	if err != nil {
		return planningcontract.RecordNodePersonalPlan{}, err
	}
	return result, nil
}

type recordNodePersonalPlanScope struct {
	plan               planningcontract.RecordNodePersonalPlan
	ctx                planningcontract.PersonalPlanContext
	owners             []string
	recordRevision     int64
	ledgerRevision     int64
	modeChanges        int64
	ownScheduleChanges int64
}

func loadRecordNodePersonalPlanScopeTx(ctx context.Context, tx *sql.Tx, collaborators planningcontract.PersonalPlanCollaborators,
	actor planningcontract.Actor, projectID, recordID, nodeID string, write bool,
) (recordNodePersonalPlanScope, error) {
	var result recordNodePersonalPlanScope
	pctx, err := collaborators.LoadContext(ctx, tx, actor, projectID, recordID, nodeID, write)
	if err != nil {
		return result, err
	}
	result.ctx = pctx
	result.owners = pctx.Owners
	result.recordRevision = pctx.RecordRevision
	result.plan.ConfiguredMode = pctx.ConfiguredMode
	result.plan.RecordRevision = pctx.WorkItemRevision
	phase, err := loadRecordNodePersonalPlanHeadTx(ctx, tx, actor, projectID, recordID, nodeID, &result)
	if err != nil {
		return result, err
	}
	if pctx.CanChangeMode != nil {
		result.plan.CanChangeMode, err = pctx.CanChangeMode(ctx, phase)
		if err != nil {
			return result, err
		}
		result.plan.CanEditOwn = result.plan.CanChangeMode && pctx.IsOwner && result.plan.Mode == planningcontract.NodeScheduleModePerPerson
	}
	return result, nil
}

func loadRecordNodePersonalPlanHeadTx(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor, projectID, recordID, nodeID string,
	scope *recordNodePersonalPlanScope,
) (string, error) {
	var phase string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(head.mode,$5), COALESCE(head.revision,0),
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
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, actor.TenantID(), projectID, recordID, nodeID,
		scope.plan.ConfiguredMode, nodeInactiveState, actorMemberID(actor)).Scan(&scope.plan.Mode, &scope.ledgerRevision, &phase,
		&scope.modeChanges, &scope.ownScheduleChanges)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errs.NotFound("record_not_found", "工作项不存在或无法访问")
	}
	return phase, err
}

func (scope recordNodePersonalPlanScope) project(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor, projectID, recordID, nodeID string) (planningcontract.RecordNodePersonalPlan, error) {
	plan, err := projectRecordNodePersonalPlanTx(ctx, tx, actor, projectID, recordID, nodeID, scope)
	if err != nil {
		return planningcontract.RecordNodePersonalPlan{}, err
	}
	plan.Revision = ""
	// RecordRevision already binds the caller and work item. Only mode history,
	// the caller's own writes and the visible projection contribute to this token.
	encoded, err := json.Marshal(struct {
		Domain, NodeID                  string
		ModeChanges, OwnScheduleChanges int64
		Plan                            planningcontract.RecordNodePersonalPlan
	}{"work-item-node-personal-plan-v1", nodeID, scope.modeChanges, scope.ownScheduleChanges, plan})
	if err != nil {
		return planningcontract.RecordNodePersonalPlan{}, err
	}
	digest := sha256.Sum256(encoded)
	plan.Revision = planningcontract.NodePersonalPlanRevision(hex.EncodeToString(digest[:]))
	return plan, nil
}

func projectRecordNodePersonalPlanTx(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor, projectID, recordID, nodeID string,
	scope recordNodePersonalPlanScope,
) (planningcontract.RecordNodePersonalPlan, error) {
	plan := scope.plan
	plan.Summary, plan.OwnSchedule, plan.Dynamic, plan.ContributorCount = nil, nil, nil, 0
	if plan.Mode == planningcontract.NodeScheduleModeNodeTotal || plan.Mode == planningcontract.NodeScheduleModeDynamic {
		var baseline *planningcontract.Schedule
		if scope.ctx.LoadNodeBaseline != nil {
			var err error
			baseline, err = scope.ctx.LoadNodeBaseline(ctx)
			if err != nil {
				return planningcontract.RecordNodePersonalPlan{}, err
			}
		}
		plan.Summary = baseline
		if plan.Mode == planningcontract.NodeScheduleModeDynamic {
			if scope.ctx.ProjectDynamic == nil {
				return planningcontract.RecordNodePersonalPlan{}, errors.New("planning dynamic projection collaborator is not configured")
			}
			summary, own, dynamic, err := scope.ctx.ProjectDynamic(ctx, baseline, scope.owners)
			if err != nil {
				return planningcontract.RecordNodePersonalPlan{}, err
			}
			plan.Summary = summary
			plan.OwnSchedule = own
			plan.Dynamic = &dynamic
		}
		return plan, nil
	}
	if len(scope.owners) == 0 {
		return plan, nil
	}
	entries, err := loadRecordNodePlanContributionsTx(ctx, tx, actor.TenantID(), projectID, recordID, nodeID, scope.owners)
	if err != nil {
		return planningcontract.RecordNodePersonalPlan{}, err
	}
	callerID := actorMemberID(actor)
	var summary planningcontract.Schedule
	for _, entry := range entries {
		if callerID != "" && callerID == entry.memberID {
			own := entry.schedule
			plan.OwnSchedule = &own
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

type recordNodePlanContribution struct {
	memberID string
	schedule planningcontract.Schedule
}

func loadRecordNodePlanContributionsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string,
	owners []string,
) ([]recordNodePlanContribution, error) {
	rows, err := tx.QueryContext(ctx, `SELECT owner.member_id, COALESCE(to_char(latest.start_date,'YYYY-MM-DD'),''),
		COALESCE(to_char(latest.due_date,'YYYY-MM-DD'),''),latest.estimate_minutes
		FROM records r CROSS JOIN unnest($5::text[]) owner(member_id)
		CROSS JOIN LATERAL (
			SELECT start_date,due_date,estimate_minutes FROM record_node_personal_plan_revisions p
			WHERE `+currentRecordNodePersonalPlan+` AND actor_member_id=owner.member_id AND change_kind='schedule'
			ORDER BY revision DESC LIMIT 1
		) latest
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)
		AND (latest.start_date IS NOT NULL OR latest.due_date IS NOT NULL OR latest.estimate_minutes IS NOT NULL)`,
		tenantID, projectID, recordID, nodeID, owners)
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(row platformdb.RowScanner) (recordNodePlanContribution, error) {
		var contribution recordNodePlanContribution
		err := row.Scan(&contribution.memberID, &contribution.schedule.StartDate, &contribution.schedule.DueDate, &contribution.schedule.EstimateMinutes)
		return contribution, err
	})
}

func insertRecordNodePersonalPlanRevisionTx(ctx context.Context, tx *sql.Tx, actor planningcontract.Actor, projectID, recordID, nodeID string,
	revision int64, mode, kind string, schedule *planningcontract.Schedule,
) error {
	start, due, estimate := schedule.Columns()
	_, err := tx.ExecContext(ctx, `INSERT INTO record_node_personal_plan_revisions
		(tenant_id,project_id,record_id,type_id,flow_config_revision,flow_key,workflow_epoch,node_id,
		revision,record_revision,actor_member_id,mode,change_kind,start_date,due_date,estimate_minutes)
		SELECT tenant_id,project_id,id,type_id,flow_config_revision,flow_key,`+recordWorkflowEpochForRecordSQL+`,$4,$5,revision,$6,$7,$8,
		NULLIF($9,'')::date,NULLIF($10,'')::date,$11
		FROM records r WHERE (tenant_id,project_id,id)=($1,$2,$3)`, actor.TenantID(), projectID, recordID, nodeID, revision,
		actor.MemberID(), mode, kind, start, due, estimate)
	return err
}
