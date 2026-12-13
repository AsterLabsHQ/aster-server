package planning

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

const invalidCrossProjectPlanDateRuleCode = planningmodel.InvalidCrossProjectPlanDateRuleCode

// UpdateCrossProjectPlanDateRule sets or removes a cross-project date rule between two plan activities.
func (s *Service) UpdateCrossProjectPlanDateRule(ctx context.Context, actor planningbiz.Actor, projectID, rootID string, input planningbiz.UpdateCrossProjectPlanDateRuleInput) (planningbiz.RecordPlanActivityDependencyResult, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	target, source, plans, projects, err := parseCrossProjectPlanDateRuleInput(projectID, rootID, input)
	if err != nil {
		return planningbiz.RecordPlanActivityDependencyResult{}, err
	}
	var result planningbiz.RecordPlanActivityDependencyResult
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		revisions, err := lockCrossProjectWriteProjects(ctx, tx, actor, projects)
		if err != nil {
			return maskCrossProjectPlanDateRuleMissing(err)
		}
		access, err := s.loadPlanWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return maskCrossProjectPlanDateRuleMissing(err)
		}
		if err := access.requirePlanMutationReadScope(ctx); err != nil {
			return err
		}
		targetRecord, err := s.writableCrossProjectPlanEndpoint(ctx, tx, actor, projectID, rootID, target)
		if err != nil {
			return maskCrossProjectPlanDateRuleMissing(err)
		}
		if _, err := s.writableCrossProjectPlanEndpoint(ctx, tx, actor, input.Source.ProjectID, input.Source.RootRecordID, source); err != nil {
			return maskCrossProjectPlanDateRuleMissing(err)
		}
		if err := access.requirePlanActivityRevision(ctx, rootID, target, input.Revision); err != nil {
			return err
		}
		current, err := findCrossProjectPlanDateRule(ctx, tx, actor.TenantID(), projectID, target, source, input)
		if err != nil {
			return err
		}
		addsRule := !input.Remove && !current.belongsTo(rootID, input.Source.RootRecordID)
		txCtx := ctx
		if addsRule {
			graph, err := authorizePlanTopology(ctx, tx, actor, true)
			if err != nil {
				return err
			}
			txCtx = graph
		}
		operation, offset, err := current.write(txCtx, access, rootID, target, source, input, true)
		if err != nil {
			return err
		}
		if addsRule {
			snapshot, err := s.loadCrossProjectPlanScheduleSnapshot(txCtx, tx, actor, revisions, plans, true)
			if err != nil {
				return maskCrossProjectPlanDateRuleMissing(err)
			}
			if err := snapshot.requireAcyclic(); err != nil {
				return err
			}
		}
		if operation != "" {
			if err := bumpPlanDependencyRevision(txCtx, access, &targetRecord); err != nil {
				return err
			}
			if err := appendCrossProjectPlanDateRuleEvent(txCtx, access, targetRecord, input, operation, offset); err != nil {
				return err
			}
		}
		revision, err := access.planActivityRevision(txCtx, rootID, target)
		if err != nil {
			return err
		}
		result = planningbiz.RecordPlanActivityDependencyResult{RecordID: targetRecord.ID, Revision: targetRecord.Revision, ActivityRevision: revision}
		return nil
	})
	return result, err
}

func parseCrossProjectPlanDateRuleInput(projectID, rootID string, input planningbiz.UpdateCrossProjectPlanDateRuleInput) (target, source planningmodel.PlanActivityEndpoint, plans []CrossProjectPlanReference, projects []string, err error) {
	if !input.Revision.Valid() {
		return target, source, nil, nil, planningbiz.Invalid("invalid_revision", "须提供目标工作项修订号")
	}
	target, targetValid := planningmodel.ParseActivityEndpoint(input.TargetID)
	source, sourceValid := planningmodel.ParseActivityEndpoint(input.Source.ActivityID)
	if !targetValid || !sourceValid || projectID == input.Source.ProjectID ||
		!configIdentifier.MatchString(projectID) || !validWorkItemID(rootID) ||
		!configIdentifier.MatchString(input.Source.ProjectID) || !validWorkItemID(input.Source.RootRecordID) ||
		!planningmodel.ValidRecordPlanRuleDate(input.SourceDate) || !planningmodel.ValidRecordPlanRuleDate(input.TargetDate) {
		return target, source, nil, nil, planningbiz.Invalid(invalidCrossProjectPlanDateRuleCode, "请选择不同项目中有效的计划活动、根工作项及开始或完成日期")
	}
	if input.Remove {
		if input.OffsetWorkdays != nil || input.Plans != nil {
			return target, source, nil, nil, planningbiz.Invalid(invalidCrossProjectPlanDateRuleCode, "移除跨项目日期规则时不能指定偏移或计划范围")
		}
		return target, source, nil, []string{projectID, input.Source.ProjectID}, nil
	}
	if input.OffsetWorkdays == nil || *input.OffsetWorkdays < -maxRecordPlanWorkdays || *input.OffsetWorkdays > maxRecordPlanWorkdays ||
		len(input.Plans) < 2 || len(input.Plans) > planningmodel.MaxCrossProjectSchedulePlans {
		return target, source, nil, nil, planningbiz.Invalid(invalidCrossProjectPlanDateRuleCode, "须提供 2 至 8 个计划和 −366 至 366 个工作日的偏移")
	}
	ordered, projectIDs, references, err := orderCrossProjectPlanReferences(input.Plans, invalidCrossProjectPlanDateRuleCode)
	if err != nil {
		return target, source, nil, nil, err
	}
	if !references[CrossProjectPlanReference{ProjectID: projectID, RecordID: rootID}] || !references[crossProjectPlanReference(input.Source)] {
		return target, source, nil, nil, planningbiz.Invalid(invalidCrossProjectPlanDateRuleCode, "计划范围须包含规则的目标与来源计划")
	}
	return target, source, ordered, projectIDs, nil
}

type crossProjectPlanDateRuleRow struct {
	id, targetRoot, sourceRoot string
	offset                     int
}

func findCrossProjectPlanDateRule(ctx context.Context, tx *sql.Tx, tenantID, projectID string, target, source planningmodel.PlanActivityEndpoint, input planningbiz.UpdateCrossProjectPlanDateRuleInput) (crossProjectPlanDateRuleRow, error) {
	var row crossProjectPlanDateRuleRow
	err := tx.QueryRowContext(ctx, `SELECT id::text,target_root_record_id,source_root_record_id,offset_workdays
		FROM cross_project_plan_date_rules WHERE
		(tenant_id,target_project_id,target_record_id,target_node_id,source_project_id,source_record_id,source_node_id,source_date,target_date)
		=($1,$2,$3,$4,$5,$6,$7,$8,$9)`, tenantID, projectID, target.RecordID, target.NodeID,
		input.Source.ProjectID, source.RecordID, source.NodeID, input.SourceDate, input.TargetDate).
		Scan(&row.id, &row.targetRoot, &row.sourceRoot, &row.offset)
	if errors.Is(err, sql.ErrNoRows) {
		return crossProjectPlanDateRuleRow{}, nil
	}
	return row, err
}

func (row crossProjectPlanDateRuleRow) belongsTo(targetRoot, sourceRoot string) bool {
	return row.id != "" && row.targetRoot == targetRoot && row.sourceRoot == sourceRoot
}

func writeCrossProjectPlanDateRule(ctx context.Context, access planAccess, rootID string, target, source planningmodel.PlanActivityEndpoint, input planningbiz.UpdateCrossProjectPlanDateRuleInput, allowUpdate bool) (string, int, error) {
	current, err := findCrossProjectPlanDateRule(ctx, access.tx, access.tenantID(), access.projectID, target, source, input)
	if err != nil {
		return "", 0, err
	}
	return current.write(ctx, access, rootID, target, source, input, allowUpdate)
}

func (row crossProjectPlanDateRuleRow) write(ctx context.Context, access planAccess, rootID string, target, source planningmodel.PlanActivityEndpoint, input planningbiz.UpdateCrossProjectPlanDateRuleInput, allowUpdate bool) (string, int, error) {
	tx, tenantID, projectID := access.tx, access.tenantID(), access.projectID
	scoped := row.belongsTo(rootID, input.Source.RootRecordID)
	if input.Remove {
		if !scoped {
			return "", 0, nil
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM cross_project_plan_date_rules WHERE tenant_id=$1 AND id=$2`, tenantID, row.id)
		return "remove", row.offset, err
	}
	if err := requireCrossProjectMilestoneRuleDate(ctx, access, projectID, target, input.TargetDate); err != nil {
		return "", 0, err
	}
	if err := requireCrossProjectMilestoneRuleDate(ctx, access, input.Source.ProjectID, source, input.SourceDate); err != nil {
		return "", 0, err
	}
	offset := *input.OffsetWorkdays
	if row.id != "" {
		if !scoped {
			return "", 0, missingCrossProjectPlanDateRule()
		}
		if row.offset == offset {
			return "", 0, nil
		}
		if !allowUpdate {
			return "", 0, conflict("cross_project_date_rule_preset_conflict", "现有跨项目日期规则的偏移与预设不同")
		}
		_, err := tx.ExecContext(ctx, `UPDATE cross_project_plan_date_rules SET offset_workdays=$3 WHERE tenant_id=$1 AND id=$2`, tenantID, row.id, offset)
		return "set", offset, err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO cross_project_plan_date_rules
		(tenant_id,id,target_project_id,target_root_record_id,target_record_id,target_node_id,
		 source_project_id,source_root_record_id,source_record_id,source_node_id,source_date,target_date,offset_workdays)
		VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12,$13)`, tenantID, uuid.NewString(), projectID, rootID,
		target.RecordID, target.NodeID, input.Source.ProjectID, input.Source.RootRecordID, source.RecordID, source.NodeID,
		input.SourceDate, input.TargetDate, offset)
	return "set", offset, err
}

func requireCrossProjectMilestoneRuleDate(ctx context.Context, access planAccess, projectID string, endpoint planningmodel.PlanActivityEndpoint, date string) error {
	if endpoint.NodeID == "" || date != "start" {
		return nil
	}
	reader, err := access.requireWorkItemNodeReads()
	if err != nil {
		return err
	}
	flow, err := reader.RecordNodeFlowTx(ctx, access.tx, access.tenantID(), projectID, endpoint.RecordID)
	if err != nil || flow == nil || flow.NodeFlow == nil {
		return err
	}
	for _, node := range flow.NodeFlow.Nodes {
		if node.ID == endpoint.NodeID && node.Milestone {
			return invalidRecordPlanMilestoneDateRule()
		}
	}
	return nil
}

func appendCrossProjectPlanDateRuleEvent(ctx context.Context, access planAccess, target workitemmodel.Record, input planningbiz.UpdateCrossProjectPlanDateRuleInput, operation string, offset int) error {
	return access.appendRecordEvent(ctx, target, planningmodel.CrossProjectPlanDateRuleUpdatedEvent,
		map[string]any{"operation": operation, "sourceDate": input.SourceDate, "targetDate": input.TargetDate, "offsetWorkdays": offset})
}

func missingCrossProjectPlanDateRule() error {
	return planningmodel.MissingCrossProjectPlanDateRule()
}

func maskCrossProjectPlanDateRuleMissing(err error) error {
	var domain *errs.Error
	if errors.As(err, &domain) && domain.Status == http.StatusNotFound {
		return missingCrossProjectPlanDateRule()
	}
	return err
}
