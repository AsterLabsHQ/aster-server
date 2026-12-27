package planning

import (
	"context"
	"database/sql"
	"encoding/json"

	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

const crossProjectPlanDateRuleIncidentSelectSQL = `, incident AS (
		SELECT * FROM cross_project_plan_date_rules
		WHERE (tenant_id,target_project_id,target_root_record_id)=($1,$3,$4)
			AND ($5::uuid IS NULL OR id > $5)
		UNION ALL
		SELECT * FROM cross_project_plan_date_rules
		WHERE (tenant_id,source_project_id,source_root_record_id)=($1,$3,$4)
			AND ($5::uuid IS NULL OR id > $5)
	)
	SELECT r.id::text,r.source_date,r.target_date,r.offset_workdays,
		r.target_project_id,r.target_root_record_id,r.target_record_id,r.target_node_id,
		r.source_project_id,r.source_root_record_id,r.source_record_id,r.source_node_id,
		target.admin, source.admin
	FROM incident r JOIN accessible_projects target ON target.id=r.target_project_id
	JOIN accessible_projects source ON source.id=r.source_project_id
	ORDER BY r.id LIMIT $6`

type crossProjectPlanDateRuleCandidate struct {
	rule                     CrossProjectPlanDateRule
	target, source           planningmodel.PlanActivityEndpoint
	targetAdmin, sourceAdmin bool
}

// ListCrossProjectPlanDateRules lists incident cross-project date rules visible to actor.
func (s *Service) ListCrossProjectPlanDateRules(ctx context.Context, actor planningbiz.Actor, projectID, rootID string, input planningbiz.CrossProjectPlanDateRuleQuery) (planningbiz.CrossProjectPlanDateRulePage, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	if automationExecutionForActor(ctx, actor) != nil {
		return planningbiz.CrossProjectPlanDateRulePage{}, applicationOperationForbidden()
	}
	if !validWorkItemID(rootID) {
		return planningbiz.CrossProjectPlanDateRulePage{}, missingCrossProjectPlanDateRule()
	}
	limit, err := planPageLimit(input.Limit)
	if err != nil {
		return planningbiz.CrossProjectPlanDateRulePage{}, err
	}
	tenantID, memberID, appID, installationID := actorScopeParts(actor)
	rawScope, _ := json.Marshal([]string{"cross_project_plan_date_rules", tenantID, memberID, appID, installationID, projectID, rootID})
	scope := planQueryChecksum(rawScope)
	afterID, err := readCrossProjectPlanDependencyPosition(input.Cursor, scope)
	if err != nil {
		return planningbiz.CrossProjectPlanDateRulePage{}, planningbiz.Invalid("invalid_cursor", "跨项目日期规则分页标识无效或不属于此计划")
	}
	var page planningbiz.CrossProjectPlanDateRulePage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		_, admin, err := projectRecordReadAccessTx(ctx, tx, actor, projectID)
		if err != nil {
			return maskCrossProjectPlanDateRuleMissing(err)
		}
		access := newPlanAccess(tx, actor, projectID, s.workItemWriter(), s.projectEvents, s.automationDates)
		access.admin = admin
		if err := access.requireRecordVisibility(ctx, rootID, actor.IsApplication()); err != nil {
			return maskCrossProjectPlanDateRuleMissing(err)
		}
		page = planningbiz.CrossProjectPlanDateRulePage{Items: make([]CrossProjectPlanDateRule, 0, limit)}
		reader := crossProjectPlanEndpointReader{
			tx: tx, actor: actor, workItem: s.workItemWriter(), events: s.projectEvents,
			anchorProjectID: projectID, anchorRootID: rootID,
			visibility: make(map[CrossProjectPlanEndpoint]bool),
		}
		const batchSize = 100
		cursor := afterID
		for {
			candidates, err := crossProjectPlanDateRuleCandidates(ctx, tx, actor, projectID, rootID, cursor, batchSize)
			if err != nil {
				return err
			}
			for _, candidate := range candidates {
				allowed, err := reader.visible(ctx, candidate.rule.Target, candidate.target, candidate.targetAdmin)
				if err != nil {
					return err
				}
				if !allowed {
					continue
				}
				allowed, err = reader.visible(ctx, candidate.rule.Source, candidate.source, candidate.sourceAdmin)
				if err != nil {
					return err
				}
				if !allowed {
					continue
				}
				if len(page.Items) == limit {
					page.NextCursor = encodeCrossProjectPlanDependencyPosition(scope, page.Items[limit-1].ID)
					return nil
				}
				page.Items = append(page.Items, candidate.rule)
			}
			if len(candidates) < batchSize {
				return nil
			}
			clear(reader.visibility)
			cursor = candidates[len(candidates)-1].rule.ID
		}
	})
	return page, err
}

func crossProjectPlanDateRuleCandidates(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID, rootID, afterID string, limit int) ([]crossProjectPlanDateRuleCandidate, error) {
	var qRows *sql.Rows
	var qErr error
	if actor.IsApplication() {
		qRows, qErr = tx.QueryContext(ctx, `WITH `+crossProjectAccessibleProjectsAppSQL+crossProjectPlanDateRuleIncidentSelectSQL,
			actor.TenantID(), actor.InstallationID(), projectID, rootID, sql.NullString{String: afterID, Valid: afterID != ""}, limit)
	} else {
		qRows, qErr = tx.QueryContext(ctx, `WITH `+crossProjectAccessibleProjectsMemberSQL+crossProjectPlanDateRuleIncidentSelectSQL,
			actor.TenantID(), actor.MemberID(), projectID, rootID, sql.NullString{String: afterID, Valid: afterID != ""}, limit)
	}
	return scanRows(qRows, qErr, func(row scanner) (crossProjectPlanDateRuleCandidate, error) {
		var candidate crossProjectPlanDateRuleCandidate
		rule := &candidate.rule
		err := row.Scan(&rule.ID, &rule.SourceDate, &rule.TargetDate, &rule.OffsetWorkdays,
			&rule.Target.ProjectID, &rule.Target.RootRecordID, &candidate.target.RecordID, &candidate.target.NodeID,
			&rule.Source.ProjectID, &rule.Source.RootRecordID, &candidate.source.RecordID, &candidate.source.NodeID,
			&candidate.targetAdmin, &candidate.sourceAdmin)
		rule.Target.ActivityID = candidate.target.ID()
		rule.Source.ActivityID = candidate.source.ID()
		return candidate, err
	})
}
