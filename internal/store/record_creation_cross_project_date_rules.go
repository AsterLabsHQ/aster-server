package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
)

type createRecordDateRulePlan struct {
	workflowID string
	bindings   []ProjectCrossProjectDateRuleBinding
	peers      []CrossProjectPlanReference
	projects   []string
	err        error
}

func (s *Store) planCreateRecordDateRules(ctx context.Context, actor Principal, projectID string, input CreateRecordInput, key string) createRecordDateRulePlan {
	enabled, err := s.hasCreateRecordDateRuleDefaults(ctx, actor, projectID, key)
	if err != nil || !enabled {
		return createRecordDateRulePlan{err: err}
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return createRecordDateRulePlan{err: err}
	}
	defer tx.Rollback()
	defaults, err := loadProjectCrossProjectDateRuleBindings(ctx, tx, actor.TenantID, projectID)
	if err != nil || len(defaults.Bindings) == 0 {
		return createRecordDateRulePlan{err: err}
	}
	revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
	if err != nil || revision == 0 {
		return createRecordDateRulePlan{err: err}
	}
	release, err := loadAdoptedSpaceRelease(ctx, tx, actor.TenantID, projectID, revision)
	if err != nil || release == nil {
		return createRecordDateRulePlan{err: err}
	}
	kind, err := configuredSpaceType(release.Configuration, input.TypeID)
	if err != nil {
		return createRecordDateRulePlan{err: err}
	}
	values, err := recordDefaults(input.Values, release.Configuration, kind)
	if err != nil {
		return createRecordDateRulePlan{err: err}
	}
	selection, err := resolveProjectCreateBusinessLine(ctx, tx, actor.TenantID, projectID, kind.BusinessLineForm, values, input.businessLineChoice(), false)
	if err != nil {
		return createRecordDateRulePlan{err: err}
	}
	workflowID := selectRecordCreationWorkflowForBusinessLine(kind, input.WorkflowID, values, selection.routingKey)
	workflow := slices.IndexFunc(release.Configuration.Workflows, func(workflow SpaceWorkflow) bool {
		return workflow.ID == workflowID && workflow.NodeFlow != nil && len(workflow.NodeFlow.CrossProjectDateRulePresets) != 0
	})
	if workflow == -1 {
		return createRecordDateRulePlan{}
	}
	bindings := dateRuleDefaultsForWorkflow(defaults.Bindings, workflowID)
	if len(bindings) == 0 {
		return createRecordDateRulePlan{}
	}
	plan := createRecordDateRulePlan{workflowID: workflowID, bindings: bindings}
	plan.peers, plan.projects, plan.err = discoverCreateRecordDateRulePeers(ctx, tx, actor, projectID, bindings)
	return plan
}

func (s *Store) hasCreateRecordDateRuleDefaults(ctx context.Context, actor Principal, projectID, key string) (bool, error) {
	query := `SELECT EXISTS (SELECT 1 FROM project_cross_project_date_rule_bindings
		WHERE (tenant_id, project_id)=($1,$2) AND bindings <> '[]'::jsonb)`
	args := []any{actor.TenantID, projectID}
	if key != "" {
		// The write transaction still authorizes the anchor and reads the
		// actual receipt. Existing requests don't need to discover peers.
		column, identity := createRecordIdempotencyIdentity(actor)
		query += ` AND NOT EXISTS (SELECT 1 FROM idempotency_keys
			WHERE tenant_id = $1 AND project_id = $2 AND ` + column + ` = $3 AND operation = 'create_record' AND key = $4)`
		args = append(args, identity, key)
	}
	var enabled bool
	err := s.db.QueryRowContext(ctx, query, args...).Scan(&enabled)
	return enabled, err
}

func dateRuleDefaultsForWorkflow(bindings []ProjectCrossProjectDateRuleBinding, workflowID string) []ProjectCrossProjectDateRuleBinding {
	var selected []ProjectCrossProjectDateRuleBinding
	for _, binding := range bindings {
		if binding.WorkflowID == workflowID {
			selected = append(selected, binding)
		}
	}
	return selected
}

func discoverCreateRecordDateRulePeers(ctx context.Context, tx *sql.Tx, actor Principal, projectID string,
	bindings []ProjectCrossProjectDateRuleBinding) ([]CrossProjectPlanReference, []string, error) {
	// Resolve every direct binding before traversing the graph. A revoked
	// bound peer must be reported as unavailable even if it is also reached
	// through another binding's connected component.
	if _, err := projectCrossProjectDateRuleBindingVersions(ctx, tx, actor, bindings, false); err != nil {
		return nil, nil, maskCreateRecordDateRuleError(err)
	}
	seen := make(map[CrossProjectPlanReference]bool)
	var plans []CrossProjectPlanReference
	for _, binding := range bindings {
		ref := crossProjectPlanReference(binding.CrossProjectPlanEndpoint)
		if seen[ref] {
			continue
		}
		snapshot, err := discoverRecordPlanScheduleSnapshot(ctx, tx, actor, ref)
		if err != nil {
			return nil, nil, maskCreateRecordDateRuleError(err)
		}
		for _, part := range snapshot.parts {
			if !seen[part.ref] {
				seen[part.ref] = true
				plans = append(plans, part.ref)
			}
		}
	}
	if len(plans) >= maxCrossProjectSchedulePlans {
		return nil, nil, createRecordDateRuleScopeChanged()
	}
	slices.SortFunc(plans, compareCrossProjectPlanReferences)
	var projects []string
	for _, plan := range plans {
		if plan.ProjectID != projectID && (len(projects) == 0 || projects[len(projects)-1] != plan.ProjectID) {
			projects = append(projects, plan.ProjectID)
		}
	}
	return plans, projects, nil
}

func applyCreateRecordDateRules(ctx context.Context, access recordAccess, configRevision int64, record *Record, flow *recordFlowSnapshot,
	plan createRecordDateRulePlan, peersLocked bool) error {
	if flow == nil || flow.NodeFlow == nil || len(flow.NodeFlow.CrossProjectDateRulePresets) == 0 {
		return nil
	}
	tx, actor, projectID := access.tx, access.actor, access.projectID
	defaults, err := loadProjectCrossProjectDateRuleBindings(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return err
	}
	current := dateRuleDefaultsForWorkflow(defaults.Bindings, record.WorkflowID)
	if len(current) == 0 {
		if plan.workflowID == record.WorkflowID && len(plan.bindings) != 0 {
			return createRecordDateRuleScopeChanged()
		}
		return nil
	}
	if plan.err != nil {
		return maskCreateRecordDateRuleError(plan.err)
	}
	if plan.workflowID != record.WorkflowID || !slices.Equal(plan.bindings, current) {
		return createRecordDateRuleScopeChanged()
	}
	if !peersLocked {
		return createRecordDateRulesUnavailable()
	}
	// Validate update access to the new root as well as create access. The
	// actual presets are the pinned definitions from this work item.
	root, err := requireRecordPlanScheduleRoot(ctx, access, record.ID)
	if err != nil {
		return maskCreateRecordDateRuleError(err)
	}
	revisions := map[string]int64{projectID: configRevision}
	for _, peerProject := range plan.projects {
		revision, _, err := authorizeRecordForm(ctx, tx, actor, peerProject, true)
		if err != nil {
			return maskCreateRecordDateRuleError(err)
		}
		if revision == 0 {
			return createRecordDateRulesUnavailable()
		}
		revisions[peerProject] = revision
	}
	bindings := make([]RecordPlanCrossProjectDateRulePresetBinding, 0, len(current))
	for _, binding := range current {
		bindings = append(bindings, RecordPlanCrossProjectDateRulePresetBinding{
			Key: binding.Key, CrossProjectPlanEndpoint: binding.CrossProjectPlanEndpoint,
		})
	}
	plans := append(slices.Clone(plan.peers), CrossProjectPlanReference{ProjectID: projectID, RecordID: record.ID})
	slices.SortFunc(plans, compareCrossProjectPlanReferences)
	result, err := applyCrossProjectDateRulePresetsInTransaction(ctx, access, root, flow.NodeFlow, bindings, plans, revisions)
	if err != nil {
		return maskCreateRecordDateRuleError(err)
	}
	record.Revision = result.Revision
	return nil
}

func createRecordDateRulesUnavailable() error {
	return conflict("cross_project_date_rule_defaults_unavailable", "项目默认日期规则当前不可用，请刷新或联系项目管理员")
}

func createRecordDateRuleScopeChanged() error {
	return conflict("cross_project_date_rule_defaults_scope_changed", "项目默认日期规则或关联计划范围已变化，请刷新后重试")
}

func maskCreateRecordDateRuleError(err error) error {
	var domain *Error
	if !errors.As(err, &domain) {
		return err
	}
	switch domain.Code {
	case "record_plan_schedule_incomplete_scope", "invalid_record_plan_schedule", "cross_project_date_rule_defaults_scope_changed":
		return createRecordDateRuleScopeChanged()
	default:
		return createRecordDateRulesUnavailable()
	}
}
