package store

import (
	"context"
	"database/sql"
	"encoding/json"
)

type CrossProjectPlanDateRuleQuery struct {
	Cursor string
	Limit  int
}

type CrossProjectPlanDateRulePage struct {
	Items      []CrossProjectPlanDateRule `json:"items"`
	NextCursor string                     `json:"nextCursor,omitempty"`
}

type crossProjectPlanDateRuleCandidate struct {
	rule                     CrossProjectPlanDateRule
	target, source           planActivityEndpoint
	targetAdmin, sourceAdmin bool
}

func (s *Store) ListCrossProjectPlanDateRules(ctx context.Context, actor Principal, projectID, rootID string, input CrossProjectPlanDateRuleQuery) (CrossProjectPlanDateRulePage, error) {
	ctx = s.withPlanningWriter(ctx)
	if automationExecutionForActor(ctx, actor) != nil {
		return CrossProjectPlanDateRulePage{}, applicationOperationForbidden()
	}
	if !ValidWorkItemID(rootID) {
		return CrossProjectPlanDateRulePage{}, missingCrossProjectPlanDateRule()
	}
	limit, err := recordPageLimit(input.Limit)
	if err != nil {
		return CrossProjectPlanDateRulePage{}, err
	}
	rawScope, _ := json.Marshal([]string{"cross_project_plan_date_rules", actor.TenantID, actor.MemberID, actor.AppID, actor.InstallationID, projectID, rootID})
	scope := recordQueryChecksum(rawScope)
	afterID, err := readCrossProjectPlanDependencyPosition(input.Cursor, scope)
	if err != nil {
		return CrossProjectPlanDateRulePage{}, invalid("invalid_cursor", "跨项目日期规则分页标识无效或不属于此计划")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return CrossProjectPlanDateRulePage{}, err
	}
	defer tx.Rollback()
	_, admin, err := projectRecordReadAccess(ctx, tx, actor, projectID)
	if err != nil {
		return CrossProjectPlanDateRulePage{}, maskCrossProjectPlanDateRuleMissing(err)
	}
	access := recordAccess{tx: tx, actor: actor, projectID: projectID, admin: admin}
	if err := access.requireRecordVisibility(ctx, rootID, true); err != nil {
		return CrossProjectPlanDateRulePage{}, maskCrossProjectPlanDateRuleMissing(err)
	}
	page := CrossProjectPlanDateRulePage{Items: make([]CrossProjectPlanDateRule, 0, limit)}
	reader := crossProjectPlanEndpointReader{tx: tx, actor: actor, visibility: make(map[CrossProjectPlanEndpoint]bool)}
	const batchSize = 100
	for {
		candidates, err := crossProjectPlanDateRuleCandidates(ctx, tx, actor, projectID, rootID, afterID, batchSize)
		if err != nil {
			return CrossProjectPlanDateRulePage{}, err
		}
		for _, candidate := range candidates {
			allowed, err := reader.visible(ctx, candidate.rule.Target, candidate.target, candidate.targetAdmin)
			if err != nil {
				return CrossProjectPlanDateRulePage{}, err
			}
			if !allowed {
				continue
			}
			allowed, err = reader.visible(ctx, candidate.rule.Source, candidate.source, candidate.sourceAdmin)
			if err != nil {
				return CrossProjectPlanDateRulePage{}, err
			}
			if !allowed {
				continue
			}
			// A cursor requires a visible lookahead rule so hidden rules do not affect pagination.
			if len(page.Items) == limit {
				page.NextCursor = encodeCrossProjectPlanDependencyPosition(scope, page.Items[limit-1].ID)
				return page, tx.Commit()
			}
			page.Items = append(page.Items, candidate.rule)
		}
		if len(candidates) < batchSize {
			return page, tx.Commit()
		}
		clear(reader.visibility)
		afterID = candidates[len(candidates)-1].rule.ID
	}
}

func crossProjectPlanDateRuleCandidates(ctx context.Context, tx *sql.Tx, actor Principal, projectID, rootID, afterID string, limit int) ([]crossProjectPlanDateRuleCandidate, error) {
	projects, identity, _ := crossSpaceAccessibleProjects(actor)
	return queryRows(ctx, tx, func(row scanner) (crossProjectPlanDateRuleCandidate, error) {
		var candidate crossProjectPlanDateRuleCandidate
		rule := &candidate.rule
		err := row.Scan(&rule.ID, &rule.SourceDate, &rule.TargetDate, &rule.OffsetWorkdays,
			&rule.Target.ProjectID, &rule.Target.RootRecordID, &candidate.target.recordID, &candidate.target.nodeID,
			&rule.Source.ProjectID, &rule.Source.RootRecordID, &candidate.source.recordID, &candidate.source.nodeID,
			&candidate.targetAdmin, &candidate.sourceAdmin)
		rule.Target.ActivityID = candidate.target.id()
		rule.Source.ActivityID = candidate.source.id()
		return candidate, err
	}, `WITH `+projects+`, incident AS (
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
	ORDER BY r.id LIMIT $6`, actor.TenantID, identity, projectID, rootID, sql.NullString{String: afterID, Valid: afterID != ""}, limit)
}
