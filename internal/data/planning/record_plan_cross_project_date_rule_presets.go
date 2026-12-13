package planning

import (
	"context"
	"database/sql"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

const invalidCrossProjectDateRulePresetBindingsCode = planningmodel.InvalidCrossProjectDateRulePresetCode

// ApplyRecordPlanCrossProjectDateRulePresets binds and applies preset cross-project date rules for rootID.
func (s *Service) ApplyRecordPlanCrossProjectDateRulePresets(ctx context.Context, actor planningbiz.Actor, projectID, rootID string,
	input planningbiz.ApplyRecordPlanCrossProjectDateRulePresetsInput) (planningbiz.RecordPlanCrossProjectDateRulePresetsResult, error) {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	seed := CrossProjectPlanReference{ProjectID: projectID, RecordID: rootID}
	plans, projects, err := parseCrossProjectDateRulePresetBindings(seed, input)
	if err != nil {
		return planningbiz.RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	var result planningbiz.RecordPlanCrossProjectDateRulePresetsResult
	err = s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		txCtx, err := authorizePlanTopology(ctx, tx, actor, true)
		if err != nil {
			return err
		}
		revisions, err := lockCrossProjectWriteProjects(txCtx, tx, actor, projects)
		if err != nil {
			return maskCrossProjectPlanDateRuleMissing(err)
		}
		access, err := s.loadPlanWriteAccess(txCtx, tx, actor, projectID)
		if err != nil {
			return maskCrossProjectPlanDateRuleMissing(err)
		}
		if err := access.requirePlanMutationReadScope(txCtx); err != nil {
			return err
		}
		root, err := requireRecordPlanScheduleRoot(txCtx, access, rootID)
		if err != nil {
			return maskCrossProjectPlanDateRuleMissing(err)
		}
		reader, err := access.requireWorkItemNodeReads()
		if err != nil {
			return err
		}
		flow, err := reader.RecordNodeFlowTx(txCtx, tx, actor.TenantID(), projectID, rootID)
		if err != nil {
			return err
		}
		if flow == nil || flow.NodeFlow == nil || len(flow.NodeFlow.CrossProjectDateRulePresets) == 0 {
			return conflict("cross_project_date_rule_presets_unavailable", "当前工作项的固定流程没有跨项目日期规则预设")
		}
		result, err = s.applyCrossProjectDateRulePresetsInTransaction(txCtx, access, root, flow.NodeFlow, input.Bindings, plans, revisions, &input.Revision, false)
		return err
	})
	return result, err
}

func (s *Service) applyCrossProjectDateRulePresetsInTransaction(ctx context.Context, access planAccess, root workitemmodel.Record, flow *configmodel.ProjectNodeFlow,
	bindings []RecordPlanCrossProjectDateRulePresetBinding, plans []CrossProjectPlanReference, revisions map[string]int64,
	expected *planningbiz.WorkItemRevision, requireLockedRuleProjects bool,
) (planningbiz.RecordPlanCrossProjectDateRulePresetsResult, error) {
	tx, actor := access.tx, access.actor
	seed := CrossProjectPlanReference{ProjectID: access.projectID, RecordID: root.ID}
	checkedNodes := make(map[string]struct{})
	for _, preset := range flow.CrossProjectDateRulePresets {
		if _, seen := checkedNodes[preset.NodeID]; seen {
			continue
		}
		local := planningmodel.PlanActivityEndpoint{RecordID: root.ID, NodeID: preset.NodeID}
		if err := requireCrossProjectPlanEndpoint(ctx, access, root.ID, local); err != nil {
			return planningbiz.RecordPlanCrossProjectDateRulePresetsResult{}, maskCrossProjectPlanDateRuleMissing(err)
		}
		checkedNodes[preset.NodeID] = struct{}{}
	}
	rules, err := bindCrossProjectDateRulePresets(seed, flow, bindings)
	if err != nil {
		return planningbiz.RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	records, err := s.loadCrossProjectDateRulePresetRecords(ctx, tx, actor, seed, root, bindings)
	if err != nil {
		return planningbiz.RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	if expected != nil {
		if err := access.requireWorkItemRevision(ctx, root.ID, *expected); err != nil {
			return planningbiz.RecordPlanCrossProjectDateRulePresetsResult{}, err
		}
	}
	changes, err := stageCrossProjectDateRulePresets(ctx, access, rules)
	if err != nil {
		return planningbiz.RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	snapshot, err := s.loadCrossProjectPlanScheduleSnapshotWithRuleProjectFence(ctx, tx, actor, revisions, plans, true, requireLockedRuleProjects)
	if err != nil {
		return planningbiz.RecordPlanCrossProjectDateRulePresetsResult{}, maskCrossProjectPlanDateRuleMissing(err)
	}
	if err := snapshot.requireAcyclic(); err != nil {
		return planningbiz.RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	bumped := make(map[CrossProjectPlanReference]bool)
	for _, change := range changes {
		target := records[change.Target]
		targetAccess := newPlanAccess(tx, actor, change.Target.ProjectID, s.workItemWriter(), s.projectEvents, s.automationDates)
		if !bumped[change.Target] {
			if err := bumpPlanDependencyRevision(ctx, targetAccess, &target); err != nil {
				return planningbiz.RecordPlanCrossProjectDateRulePresetsResult{}, err
			}
			records[change.Target] = target
			bumped[change.Target] = true
		}
		if err := appendCrossProjectPlanDateRuleEvent(ctx, targetAccess, target, change.Input, "set", *change.Input.OffsetWorkdays); err != nil {
			return planningbiz.RecordPlanCrossProjectDateRulePresetsResult{}, err
		}
	}
	result := planningbiz.RecordPlanCrossProjectDateRulePresetsResult{RecordID: root.ID, Revision: records[seed].Revision, ChangedCount: len(changes)}
	if expected == nil {
		return result, nil
	}
	revs, err := access.loadWorkItemRevisions(ctx, []string{root.ID}, true)
	if err != nil {
		return planningbiz.RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	result.WorkItemRevision = revs[root.ID]
	return result, nil
}

func parseCrossProjectDateRulePresetBindings(seed CrossProjectPlanReference, input planningbiz.ApplyRecordPlanCrossProjectDateRulePresetsInput) ([]CrossProjectPlanReference, []string, error) {
	if !input.Revision.Valid() || len(input.Bindings) == 0 || len(input.Bindings) > planningmodel.MaxProjectCrossProjectDateRulePeers ||
		len(input.Plans) < 2 || len(input.Plans) > planningmodel.MaxCrossProjectSchedulePlans {
		return nil, nil, planningbiz.Invalid(invalidCrossProjectDateRulePresetBindingsCode, "须提供当前工作项修订号、1 至 16 条活动绑定和完整的 2 至 8 个计划")
	}
	plans, projects, references, err := orderCrossProjectPlanReferences(input.Plans, invalidCrossProjectDateRulePresetBindingsCode)
	if err != nil {
		return nil, nil, err
	}
	if !references[seed] {
		return nil, nil, planningbiz.Invalid(invalidCrossProjectDateRulePresetBindingsCode, "计划范围须包含当前工作项的计划")
	}
	keys := make(map[string]bool, len(input.Bindings))
	for _, binding := range input.Bindings {
		_, valid := planningmodel.ParseActivityEndpoint(binding.ActivityID)
		if !valid || !configIdentifier.MatchString(binding.Key) || keys[binding.Key] || !binding.Revision.Valid() ||
			binding.ProjectID == seed.ProjectID || !references[crossProjectPlanReference(binding.CrossProjectPlanEndpoint)] {
			return nil, nil, planningbiz.Invalid(invalidCrossProjectDateRulePresetBindingsCode, "每个绑定须提供唯一键、所选其他项目中的活动和有效的工作项修订号")
		}
		keys[binding.Key] = true
	}
	return plans, projects, nil
}

func bindCrossProjectDateRulePresets(seed CrossProjectPlanReference, flow *configmodel.ProjectNodeFlow,
	bindings []RecordPlanCrossProjectDateRulePresetBinding) ([]CrossProjectPlanDateRule, error) {
	peers := indexBy(bindings, func(binding RecordPlanCrossProjectDateRulePresetBinding) string { return binding.Key })
	used := make(map[string]bool, len(peers))
	nodes := indexBy(flow.Nodes, func(node configmodel.ProjectWorkflowNode) string { return node.ID })
	type ruleKey struct {
		sourceProjectID, sourceActivityID, targetProjectID, targetActivityID, sourceDate, targetDate string
	}
	seen := make(map[ruleKey]bool, len(flow.CrossProjectDateRulePresets))
	rules := make([]CrossProjectPlanDateRule, 0, len(flow.CrossProjectDateRulePresets))
	for _, preset := range flow.CrossProjectDateRulePresets {
		if _, exists := nodes[preset.NodeID]; !exists {
			return nil, missingCrossProjectPlanDateRule()
		}
		peer, ok := peers[preset.PeerKey]
		if !ok {
			return nil, planningbiz.Invalid(invalidCrossProjectDateRulePresetBindingsCode, "须绑定固定流程预设中的全部对端活动键")
		}
		used[preset.PeerKey] = true
		localNode := planningmodel.PlanActivityEndpoint{RecordID: seed.RecordID, NodeID: preset.NodeID}
		local := CrossProjectPlanEndpoint{ProjectID: seed.ProjectID, RootRecordID: seed.RecordID, ActivityID: localNode.ID()}
		source, target := peer.CrossProjectPlanEndpoint, local
		if preset.Direction == planningmodel.ProjectCrossProjectDateRuleLocalToPeer {
			source, target = target, source
		}
		key := ruleKey{source.ProjectID, source.ActivityID, target.ProjectID, target.ActivityID, preset.SourceDate, preset.TargetDate}
		if seen[key] {
			return nil, planningbiz.Invalid(invalidCrossProjectDateRulePresetBindingsCode, "绑定后的同一活动对与日期端点不能重复")
		}
		seen[key] = true
		rules = append(rules, CrossProjectPlanDateRule{
			Source: source, Target: target, SourceDate: preset.SourceDate,
			TargetDate: preset.TargetDate, OffsetWorkdays: preset.OffsetWorkdays,
		})
	}
	if len(used) != len(peers) {
		return nil, planningbiz.Invalid(invalidCrossProjectDateRulePresetBindingsCode, "绑定键必须来自当前工作项固定流程的日期规则预设")
	}
	return rules, nil
}

func (s *Service) loadCrossProjectDateRulePresetRecords(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, seed CrossProjectPlanReference, root workitemmodel.Record,
	bindings []RecordPlanCrossProjectDateRulePresetBinding) (map[CrossProjectPlanReference]workitemmodel.Record, error) {
	records := map[CrossProjectPlanReference]workitemmodel.Record{seed: root}
	checked := make(map[CrossProjectPlanEndpoint]workitemmodel.Record, len(bindings))
	for _, binding := range bindings {
		ref := binding.CrossProjectPlanEndpoint
		endpoint, _ := planningmodel.ParseActivityEndpoint(binding.ActivityID)
		record, ok := checked[ref]
		if !ok {
			var err error
			record, err = s.writableCrossProjectPlanEndpoint(ctx, tx, actor, ref.ProjectID, ref.RootRecordID, endpoint)
			if err != nil {
				return nil, maskCrossProjectPlanDateRuleMissing(err)
			}
			checked[ref] = record
		}
		if binding.Revision != "" {
			access, err := s.loadPlanWriteAccess(ctx, tx, actor, ref.ProjectID)
			if err != nil {
				return nil, maskCrossProjectPlanDateRuleMissing(err)
			}
			if err := access.requirePlanActivityRevision(ctx, ref.RootRecordID, endpoint, binding.Revision); err != nil {
				return nil, err
			}
		}
		records[CrossProjectPlanReference{ProjectID: ref.ProjectID, RecordID: record.ID}] = record
	}
	return records, nil
}

func stageCrossProjectDateRulePresets(ctx context.Context, access planAccess, rules []CrossProjectPlanDateRule) ([]planningmodel.StagedCrossProjectDateRuleChange, error) {
	changes := make([]planningmodel.StagedCrossProjectDateRuleChange, 0, len(rules))
	for _, rule := range rules {
		source, _ := planningmodel.ParseActivityEndpoint(rule.Source.ActivityID)
		target, _ := planningmodel.ParseActivityEndpoint(rule.Target.ActivityID)
		offset := rule.OffsetWorkdays
		input := planningbiz.UpdateCrossProjectPlanDateRuleInput{
			Source: rule.Source, SourceDate: rule.SourceDate,
			TargetDate: rule.TargetDate, OffsetWorkdays: &offset,
		}
		targetAccess := access
		targetAccess.projectID = rule.Target.ProjectID
		operation, _, err := writeCrossProjectPlanDateRule(ctx, targetAccess, rule.Target.RootRecordID, target, source, input, false)
		if err != nil {
			return nil, err
		}
		if operation == "set" {
			changes = append(changes, planningmodel.StagedCrossProjectDateRuleChange{
				Target: CrossProjectPlanReference{ProjectID: rule.Target.ProjectID, RecordID: target.RecordID},
				Input:  input,
			})
		}
	}
	return changes, nil
}

func markRecordCreateDateRulesPendingTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) error {
	_, err := tx.ExecContext(ctx, `INSERT INTO record_plan_pending_date_rules
		(tenant_id,project_id,record_id,flow_config_revision,flow_key,binding_revision)
		SELECT record.tenant_id,record.project_id,record.id,record.flow_config_revision,record.flow_key,defaults.revision
		FROM records record JOIN project_cross_project_date_rule_bindings defaults
			ON (defaults.tenant_id,defaults.project_id)=(record.tenant_id,record.project_id)
		WHERE (record.tenant_id,record.project_id,record.id)=($1,$2,$3)
		ON CONFLICT (tenant_id,project_id,record_id) DO NOTHING`, tenantID, projectID, recordID)
	return err
}
