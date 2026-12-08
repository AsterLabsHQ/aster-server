package store

import (
	"context"
	"database/sql"
	"errors"
	"net/http"

	"github.com/google/uuid"
)

const invalidCrossProjectPlanDateRuleCode = "invalid_cross_project_plan_date_rule"

type CrossProjectPlanDateRule struct {
	ID             string                   `json:"id"`
	Target         CrossProjectPlanEndpoint `json:"target"`
	Source         CrossProjectPlanEndpoint `json:"source"`
	SourceDate     string                   `json:"sourceDate"`
	TargetDate     string                   `json:"targetDate"`
	OffsetWorkdays int                      `json:"offsetWorkdays"`
}

type UpdateCrossProjectPlanDateRuleInput struct {
	TargetID       string                      `json:"targetId"`
	Source         CrossProjectPlanEndpoint    `json:"source"`
	Revision       PlanActivityRevision        `json:"revision"`
	SourceDate     string                      `json:"sourceDate"`
	TargetDate     string                      `json:"targetDate"`
	OffsetWorkdays *int                        `json:"offsetWorkdays,omitempty"`
	Remove         bool                        `json:"remove,omitempty"`
	Plans          []CrossProjectPlanReference `json:"plans,omitempty"`
}

func (s *Store) UpdateCrossProjectPlanDateRule(ctx context.Context, actor Principal, projectID, rootID string, input UpdateCrossProjectPlanDateRuleInput) (RecordPlanActivityDependencyResult, error) {
	ctx = s.withNotificationWriter(ctx)
	target, source, plans, projects, err := parseCrossProjectPlanDateRuleInput(projectID, rootID, input)
	if err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	defer tx.Rollback()
	revisions, err := lockCrossProjectWriteProjects(ctx, tx, actor, projects)
	if err != nil {
		return RecordPlanActivityDependencyResult{}, maskCrossProjectPlanDateRuleMissing(err)
	}
	access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordPlanActivityDependencyResult{}, maskCrossProjectPlanDateRuleMissing(err)
	}
	if err := access.requirePlanMutationReadScope(ctx); err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	targetRecord, err := writableCrossProjectPlanEndpoint(ctx, tx, actor, projectID, rootID, target)
	if err != nil {
		return RecordPlanActivityDependencyResult{}, maskCrossProjectPlanDateRuleMissing(err)
	}
	if _, err := writableCrossProjectPlanEndpoint(ctx, tx, actor, input.Source.ProjectID, input.Source.RootRecordID, source); err != nil {
		return RecordPlanActivityDependencyResult{}, maskCrossProjectPlanDateRuleMissing(err)
	}
	if err := access.requirePlanActivityRevision(ctx, rootID, target, input.Revision); err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	current, err := findCrossProjectPlanDateRule(ctx, tx, actor.TenantID, projectID, target, source, input)
	if err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	addsRule := !input.Remove && !current.belongsTo(rootID, input.Source.RootRecordID)
	if addsRule {
		graph, err := authorizePlanTopology(ctx, tx, actor, true)
		if err != nil {
			return RecordPlanActivityDependencyResult{}, err
		}
		ctx = graph
	}
	operation, offset, err := current.write(ctx, tx, actor.TenantID, projectID, rootID, target, source, input, true)
	if err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	if addsRule {
		// An exact offset change preserves the graph. Only a new rule needs
		// the complete scope and the cycle check after insertion.
		snapshot, err := s.loadCrossProjectPlanScheduleSnapshot(ctx, tx, actor, revisions, plans, true)
		if err != nil {
			return RecordPlanActivityDependencyResult{}, maskCrossProjectPlanDateRuleMissing(err)
		}
		if err := snapshot.requireAcyclic(); err != nil {
			return RecordPlanActivityDependencyResult{}, err
		}
	}
	if operation != "" {
		if err := bumpPlanDependencyRevision(ctx, tx, actor.TenantID, projectID, &targetRecord); err != nil {
			return RecordPlanActivityDependencyResult{}, err
		}
		if err := appendCrossProjectPlanDateRuleEvent(ctx, tx, actor, projectID, targetRecord, input, operation, offset); err != nil {
			return RecordPlanActivityDependencyResult{}, err
		}
	}
	revision, err := access.planActivityRevision(ctx, rootID, target)
	if err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return RecordPlanActivityDependencyResult{}, err
	}
	return RecordPlanActivityDependencyResult{RecordID: targetRecord.ID, Revision: targetRecord.Revision, ActivityRevision: revision}, nil
}

func parseCrossProjectPlanDateRuleInput(projectID, rootID string, input UpdateCrossProjectPlanDateRuleInput) (target, source planActivityEndpoint, plans []CrossProjectPlanReference, projects []string, err error) {
	if !input.Revision.Valid() {
		return target, source, nil, nil, invalid("invalid_revision", "须提供目标工作项修订号")
	}
	target, targetValid := parsePlanActivityEndpoint(input.TargetID)
	source, sourceValid := parsePlanActivityEndpoint(input.Source.ActivityID)
	if !targetValid || !sourceValid || projectID == input.Source.ProjectID ||
		!configIdentifier.MatchString(projectID) || !ValidWorkItemID(rootID) ||
		!configIdentifier.MatchString(input.Source.ProjectID) || !ValidWorkItemID(input.Source.RootRecordID) ||
		!validRecordPlanRuleDate(input.SourceDate) || !validRecordPlanRuleDate(input.TargetDate) {
		return target, source, nil, nil, invalid(invalidCrossProjectPlanDateRuleCode, "请选择不同项目中有效的计划活动、根工作项及开始或完成日期")
	}
	if input.Remove {
		if input.OffsetWorkdays != nil || input.Plans != nil {
			return target, source, nil, nil, invalid(invalidCrossProjectPlanDateRuleCode, "移除跨项目日期规则时不能指定偏移或计划范围")
		}
		return target, source, nil, []string{projectID, input.Source.ProjectID}, nil
	}
	if input.OffsetWorkdays == nil || *input.OffsetWorkdays < -maxRecordPlanWorkdays || *input.OffsetWorkdays > maxRecordPlanWorkdays ||
		len(input.Plans) < 2 || len(input.Plans) > maxCrossProjectSchedulePlans {
		return target, source, nil, nil, invalid(invalidCrossProjectPlanDateRuleCode, "须提供 2 至 8 个计划和 −366 至 366 个工作日的偏移")
	}
	ordered, projectIDs, references, err := orderCrossProjectPlanReferences(input.Plans, invalidCrossProjectPlanDateRuleCode)
	if err != nil {
		return target, source, nil, nil, err
	}
	if !references[CrossProjectPlanReference{ProjectID: projectID, RecordID: rootID}] || !references[crossProjectPlanReference(input.Source)] {
		return target, source, nil, nil, invalid(invalidCrossProjectPlanDateRuleCode, "计划范围须包含规则的目标与来源计划")
	}
	return target, source, ordered, projectIDs, nil
}

type crossProjectPlanDateRuleRow struct {
	id, targetRoot, sourceRoot string
	offset                     int
}

func findCrossProjectPlanDateRule(ctx context.Context, tx *sql.Tx, tenantID, projectID string, target, source planActivityEndpoint, input UpdateCrossProjectPlanDateRuleInput) (crossProjectPlanDateRuleRow, error) {
	var row crossProjectPlanDateRuleRow
	err := tx.QueryRowContext(ctx, `SELECT id::text,target_root_record_id,source_root_record_id,offset_workdays
		FROM cross_project_plan_date_rules WHERE
		(tenant_id,target_project_id,target_record_id,target_node_id,source_project_id,source_record_id,source_node_id,source_date,target_date)
		=($1,$2,$3,$4,$5,$6,$7,$8,$9)`, tenantID, projectID, target.recordID, target.nodeID,
		input.Source.ProjectID, source.recordID, source.nodeID, input.SourceDate, input.TargetDate).
		Scan(&row.id, &row.targetRoot, &row.sourceRoot, &row.offset)
	if errors.Is(err, sql.ErrNoRows) {
		return crossProjectPlanDateRuleRow{}, nil
	}
	return row, err
}

func (row crossProjectPlanDateRuleRow) belongsTo(targetRoot, sourceRoot string) bool {
	return row.id != "" && row.targetRoot == targetRoot && row.sourceRoot == sourceRoot
}

func writeCrossProjectPlanDateRule(ctx context.Context, tx *sql.Tx, tenantID, projectID, rootID string, target, source planActivityEndpoint, input UpdateCrossProjectPlanDateRuleInput, allowUpdate bool) (string, int, error) {
	current, err := findCrossProjectPlanDateRule(ctx, tx, tenantID, projectID, target, source, input)
	if err != nil {
		return "", 0, err
	}
	return current.write(ctx, tx, tenantID, projectID, rootID, target, source, input, allowUpdate)
}

func (row crossProjectPlanDateRuleRow) write(ctx context.Context, tx *sql.Tx, tenantID, projectID, rootID string, target, source planActivityEndpoint, input UpdateCrossProjectPlanDateRuleInput, allowUpdate bool) (string, int, error) {
	scoped := row.belongsTo(rootID, input.Source.RootRecordID)
	if input.Remove {
		if !scoped {
			return "", 0, nil
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM cross_project_plan_date_rules WHERE tenant_id=$1 AND id=$2`, tenantID, row.id)
		return "remove", row.offset, err
	}
	if err := requireCrossProjectMilestoneRuleDate(ctx, tx, tenantID, projectID, target, input.TargetDate); err != nil {
		return "", 0, err
	}
	if err := requireCrossProjectMilestoneRuleDate(ctx, tx, tenantID, input.Source.ProjectID, source, input.SourceDate); err != nil {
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
		target.recordID, target.nodeID, input.Source.ProjectID, input.Source.RootRecordID, source.recordID, source.nodeID,
		input.SourceDate, input.TargetDate, offset)
	return "set", offset, err
}

func requireCrossProjectMilestoneRuleDate(ctx context.Context, tx *sql.Tx, tenantID, projectID string, endpoint planActivityEndpoint, date string) error {
	if endpoint.nodeID == "" || date != "start" {
		return nil
	}
	flow, err := recordNodeFlow(ctx, tx, tenantID, projectID, endpoint.recordID)
	if err != nil || flow == nil || flow.NodeFlow == nil {
		return err
	}
	for _, node := range flow.NodeFlow.Nodes {
		if node.ID == endpoint.nodeID && node.Milestone {
			return invalidRecordPlanMilestoneDateRule()
		}
	}
	return nil
}

const crossProjectPlanDateRuleUpdatedEvent = "work_item.cross_project_plan_date_rule_updated"

func appendCrossProjectPlanDateRuleEvent(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, target Record, input UpdateCrossProjectPlanDateRuleInput, operation string, offset int) error {
	return appendEvent(ctx, tx, actor, projectID, crossProjectPlanDateRuleUpdatedEvent, recordResource(target),
		map[string]any{"operation": operation, "sourceDate": input.SourceDate, "targetDate": input.TargetDate, "offsetWorkdays": offset})
}

func missingCrossProjectPlanDateRule() error {
	return missing("cross_project_plan_date_rule_not_found", "跨项目日期规则的计划活动不存在或无法访问")
}

func maskCrossProjectPlanDateRuleMissing(err error) error {
	var domain *Error
	if errors.As(err, &domain) && domain.Status == http.StatusNotFound {
		return missingCrossProjectPlanDateRule()
	}
	return err
}
