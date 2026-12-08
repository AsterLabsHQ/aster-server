package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authzsql"
)

const invalidCrossProjectDateRulePresetBindingsCode = "invalid_cross_project_date_rule_preset_bindings"

type RecordPlanCrossProjectDateRulePresetBinding struct {
	CrossProjectPlanEndpoint
	Key      string               `json:"key"`
	Revision PlanActivityRevision `json:"revision"`
}

type ApplyRecordPlanCrossProjectDateRulePresetsInput struct {
	Revision WorkItemRevision                              `json:"revision"`
	Bindings []RecordPlanCrossProjectDateRulePresetBinding `json:"bindings"`
	Plans    []CrossProjectPlanReference                   `json:"plans"`
}

type RecordPlanCrossProjectDateRulePresetsResult struct {
	RecordID         string           `json:"recordId"`
	Revision         int64            `json:"-"`
	WorkItemRevision WorkItemRevision `json:"revision"`
	ChangedCount     int              `json:"changedCount"`
}

func (s *Store) ApplyRecordPlanCrossProjectDateRulePresets(ctx context.Context, actor Principal, projectID, rootID string,
	input ApplyRecordPlanCrossProjectDateRulePresetsInput) (RecordPlanCrossProjectDateRulePresetsResult, error) {
	ctx = s.withNotificationWriter(ctx)
	seed := CrossProjectPlanReference{ProjectID: projectID, RecordID: rootID}
	plans, projects, err := parseCrossProjectDateRulePresetBindings(seed, input)
	if err != nil {
		return RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	defer tx.Rollback()
	ctx, err = authorizePlanTopology(ctx, tx, actor, true)
	if err != nil {
		return RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	revisions, err := lockCrossProjectWriteProjects(ctx, tx, actor, projects)
	if err != nil {
		return RecordPlanCrossProjectDateRulePresetsResult{}, maskCrossProjectPlanDateRuleMissing(err)
	}
	access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordPlanCrossProjectDateRulePresetsResult{}, maskCrossProjectPlanDateRuleMissing(err)
	}
	if err := access.requirePlanMutationReadScope(ctx); err != nil {
		return RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	root, err := requireRecordPlanScheduleRoot(ctx, access, rootID)
	if err != nil {
		return RecordPlanCrossProjectDateRulePresetsResult{}, maskCrossProjectPlanDateRuleMissing(err)
	}
	flow, err := recordNodeFlow(ctx, tx, actor.TenantID, projectID, rootID)
	if err != nil {
		return RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	if flow == nil || flow.NodeFlow == nil || len(flow.NodeFlow.CrossProjectDateRulePresets) == 0 {
		return RecordPlanCrossProjectDateRulePresetsResult{}, conflict("cross_project_date_rule_presets_unavailable", "当前工作项的固定流程没有跨项目日期规则预设")
	}
	result, err := s.applyCrossProjectDateRulePresetsInTransaction(ctx, access, root, flow.NodeFlow, input.Bindings, plans, revisions, &input.Revision, false)
	if err != nil {
		return RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	return result, nil
}

func (s *Store) applyCrossProjectDateRulePresetsInTransaction(ctx context.Context, access recordAccess, root Record, flow *ProjectNodeFlow,
	bindings []RecordPlanCrossProjectDateRulePresetBinding, plans []CrossProjectPlanReference, revisions map[string]int64,
	expected *WorkItemRevision, requireLockedRuleProjects bool,
) (RecordPlanCrossProjectDateRulePresetsResult, error) {
	tx, actor := access.tx, access.actor
	seed := CrossProjectPlanReference{ProjectID: access.projectID, RecordID: root.ID}
	checkedNodes := make(map[string]struct{})
	for _, preset := range flow.CrossProjectDateRulePresets {
		if _, seen := checkedNodes[preset.NodeID]; seen {
			continue
		}
		local := planActivityEndpoint{recordID: root.ID, nodeID: preset.NodeID}
		if err := requireCrossProjectPlanEndpoint(ctx, access, root.ID, local); err != nil {
			return RecordPlanCrossProjectDateRulePresetsResult{}, maskCrossProjectPlanDateRuleMissing(err)
		}
		checkedNodes[preset.NodeID] = struct{}{}
	}
	rules, err := bindCrossProjectDateRulePresets(seed, flow, bindings)
	if err != nil {
		return RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	records, err := loadCrossProjectDateRulePresetRecords(ctx, tx, actor, seed, root, bindings)
	if err != nil {
		return RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	if expected != nil {
		if err := access.requireWorkItemRevision(ctx, root.ID, *expected); err != nil {
			return RecordPlanCrossProjectDateRulePresetsResult{}, err
		}
	}
	changes, err := stageCrossProjectDateRulePresets(ctx, tx, actor.TenantID, rules)
	if err != nil {
		return RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	// Check the complete graph only after staging all rules so conflicts between
	// different bindings roll back the whole operation.
	snapshot, err := s.loadCrossProjectPlanScheduleSnapshotWithRuleProjectFence(ctx, tx, actor, revisions, plans, true, requireLockedRuleProjects)
	if err != nil {
		return RecordPlanCrossProjectDateRulePresetsResult{}, maskCrossProjectPlanDateRuleMissing(err)
	}
	if err := snapshot.requireAcyclic(); err != nil {
		return RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	bumped := make(map[CrossProjectPlanReference]bool)
	for _, change := range changes {
		target := records[change.target]
		if !bumped[change.target] {
			if err := bumpPlanDependencyRevision(ctx, tx, actor.TenantID, change.target.ProjectID, &target); err != nil {
				return RecordPlanCrossProjectDateRulePresetsResult{}, err
			}
			records[change.target] = target
			bumped[change.target] = true
		}
		if err := appendCrossProjectPlanDateRuleEvent(ctx, tx, actor, change.target.ProjectID, target, change.input, "set", *change.input.OffsetWorkdays); err != nil {
			return RecordPlanCrossProjectDateRulePresetsResult{}, err
		}
	}
	result := RecordPlanCrossProjectDateRulePresetsResult{RecordID: root.ID, Revision: records[seed].Revision, ChangedCount: len(changes)}
	if expected == nil {
		return result, nil
	}
	result.WorkItemRevision, err = access.workItemRevision(ctx, root.ID, authzsql.Active)
	return result, err
}

func parseCrossProjectDateRulePresetBindings(seed CrossProjectPlanReference, input ApplyRecordPlanCrossProjectDateRulePresetsInput) ([]CrossProjectPlanReference, []string, error) {
	if !input.Revision.Valid() || len(input.Bindings) == 0 || len(input.Bindings) > maxProjectCrossProjectDateRulePeers ||
		len(input.Plans) < 2 || len(input.Plans) > maxCrossProjectSchedulePlans {
		return nil, nil, invalid(invalidCrossProjectDateRulePresetBindingsCode, "须提供当前工作项修订号、1 至 16 条活动绑定和完整的 2 至 8 个计划")
	}
	plans, projects, references, err := orderCrossProjectPlanReferences(input.Plans, invalidCrossProjectDateRulePresetBindingsCode)
	if err != nil {
		return nil, nil, err
	}
	if !references[seed] {
		return nil, nil, invalid(invalidCrossProjectDateRulePresetBindingsCode, "计划范围须包含当前工作项的计划")
	}
	keys := make(map[string]bool, len(input.Bindings))
	for _, binding := range input.Bindings {
		_, valid := parsePlanActivityEndpoint(binding.ActivityID)
		if !valid || !configIdentifier.MatchString(binding.Key) || keys[binding.Key] || !binding.Revision.Valid() ||
			binding.ProjectID == seed.ProjectID || !references[crossProjectPlanReference(binding.CrossProjectPlanEndpoint)] {
			return nil, nil, invalid(invalidCrossProjectDateRulePresetBindingsCode, "每个绑定须提供唯一键、所选其他项目中的活动和有效的工作项修订号")
		}
		keys[binding.Key] = true
	}
	return plans, projects, nil
}

func bindCrossProjectDateRulePresets(seed CrossProjectPlanReference, flow *ProjectNodeFlow,
	bindings []RecordPlanCrossProjectDateRulePresetBinding) ([]CrossProjectPlanDateRule, error) {
	peers := indexBy(bindings, func(binding RecordPlanCrossProjectDateRulePresetBinding) string { return binding.Key })
	used := make(map[string]bool, len(peers))
	nodes := indexBy(flow.Nodes, func(node ProjectWorkflowNode) string { return node.ID })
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
			return nil, invalid(invalidCrossProjectDateRulePresetBindingsCode, "须绑定固定流程预设中的全部对端活动键")
		}
		used[preset.PeerKey] = true
		localNode := planActivityEndpoint{recordID: seed.RecordID, nodeID: preset.NodeID}
		local := CrossProjectPlanEndpoint{ProjectID: seed.ProjectID, RootRecordID: seed.RecordID, ActivityID: localNode.id()}
		source, target := peer.CrossProjectPlanEndpoint, local
		if preset.Direction == projectCrossProjectDateRuleLocalToPeer {
			source, target = target, source
		}
		key := ruleKey{source.ProjectID, source.ActivityID, target.ProjectID, target.ActivityID, preset.SourceDate, preset.TargetDate}
		if seen[key] {
			return nil, invalid(invalidCrossProjectDateRulePresetBindingsCode, "绑定后的同一活动对与日期端点不能重复")
		}
		seen[key] = true
		rules = append(rules, CrossProjectPlanDateRule{Source: source, Target: target, SourceDate: preset.SourceDate,
			TargetDate: preset.TargetDate, OffsetWorkdays: preset.OffsetWorkdays})
	}
	if len(used) != len(peers) {
		return nil, invalid(invalidCrossProjectDateRulePresetBindingsCode, "绑定键必须来自当前工作项固定流程的日期规则预设")
	}
	return rules, nil
}

func loadCrossProjectDateRulePresetRecords(ctx context.Context, tx *sql.Tx, actor Principal, seed CrossProjectPlanReference, root Record,
	bindings []RecordPlanCrossProjectDateRulePresetBinding) (map[CrossProjectPlanReference]Record, error) {
	records := map[CrossProjectPlanReference]Record{seed: root}
	checked := make(map[CrossProjectPlanEndpoint]Record, len(bindings))
	for _, binding := range bindings {
		ref := binding.CrossProjectPlanEndpoint
		endpoint, _ := parsePlanActivityEndpoint(binding.ActivityID)
		record, ok := checked[ref]
		if !ok {
			var err error
			record, err = writableCrossProjectPlanEndpoint(ctx, tx, actor, ref.ProjectID, ref.RootRecordID, endpoint)
			if err != nil {
				return nil, maskCrossProjectPlanDateRuleMissing(err)
			}
			checked[ref] = record
		}
		// Explicit preset applications always carry a revision. Project defaults
		// intentionally bind the authorized current version of the peer record.
		if binding.Revision != "" {
			access, err := loadRecordWriteAccess(ctx, tx, actor, ref.ProjectID)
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

type crossProjectDateRulePresetChange struct {
	target CrossProjectPlanReference
	input  UpdateCrossProjectPlanDateRuleInput
}

func stageCrossProjectDateRulePresets(ctx context.Context, tx *sql.Tx, tenantID string, rules []CrossProjectPlanDateRule) ([]crossProjectDateRulePresetChange, error) {
	changes := make([]crossProjectDateRulePresetChange, 0, len(rules))
	for _, rule := range rules {
		source, _ := parsePlanActivityEndpoint(rule.Source.ActivityID)
		target, _ := parsePlanActivityEndpoint(rule.Target.ActivityID)
		input := UpdateCrossProjectPlanDateRuleInput{Source: rule.Source, SourceDate: rule.SourceDate,
			TargetDate: rule.TargetDate, OffsetWorkdays: &rule.OffsetWorkdays}
		operation, _, err := writeCrossProjectPlanDateRule(ctx, tx, tenantID, rule.Target.ProjectID, rule.Target.RootRecordID, target, source, input, false)
		if err != nil {
			return nil, err
		}
		if operation == "set" {
			changes = append(changes, crossProjectDateRulePresetChange{
				target: CrossProjectPlanReference{ProjectID: rule.Target.ProjectID, RecordID: target.recordID}, input: input,
			})
		}
	}
	return changes, nil
}
