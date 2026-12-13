package planning

import (
	"context"
	"database/sql"
	"slices"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	planningtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/planning"
)

const applyPendingRecordPlanDateRulesPermission = planningmodel.ApplyPendingRecordPlanDateRulesPerm

func pendingRecordPlanDateRulesAuthorityRequired() error {
	return &errs.Error{
		Code:    "record_plan_pending_date_rules_admin_required",
		Message: "手动应用待办日期规则需要当前租户管理员及所有相关项目的直接管理员权限",
		Status:  403,
	}
}

func stalePendingRecordPlanDateRules() error {
	return conflict("stale_record_plan_pending_date_rules_revision", "待办日期规则配置已变更，请重新查看后确认")
}

func pendingRecordPlanDateRulesUnavailable() error {
	return conflict("record_plan_pending_date_rules_unavailable", "当前固定流程没有完整的跨项目日期规则绑定，请补齐项目默认设置后重试")
}

type pendingRecordPlanDateRules struct {
	proof    *RecordPlanPendingDateRuleProof
	flow     *configmodel.ProjectNodeFlow
	defaults []ProjectCrossProjectDateRuleBinding
	bindings []RecordPlanCrossProjectDateRulePresetBinding
}

// ApplyRecordPlanPendingDateRules applies pending cross-project date rules created during record creation.
func (s *Service) ApplyRecordPlanPendingDateRules(ctx context.Context, actor planningbiz.Actor, projectID, recordID string, revision planningbiz.PendingDateRuleRevision) error {
	ctx = planningtx.WithWriter(ctx, s.Writer())
	if !configIdentifier.MatchString(projectID) || !validWorkItemID(recordID) || !revision.Valid() {
		return planningbiz.Invalid("invalid_record_plan_pending_date_rules", "请提供有效的项目、工作项和待办日期规则版本")
	}
	seed := CrossProjectPlanReference{ProjectID: projectID, RecordID: recordID}
	plans, projects, err := s.discoverPendingRecordPlanDateRuleScope(ctx, actor, seed, revision)
	if err != nil || len(plans) == 0 {
		return err
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		txCtx, err := authorizePendingRecordPlanDateRules(ctx, tx, actor, projectID, true)
		if err != nil {
			return err
		}
		revisions, err := requirePendingRecordPlanDateRuleProjects(txCtx, tx, actor, projects, true)
		if err != nil {
			return err
		}
		access, root, pending, err := s.loadPendingRecordPlanDateRules(txCtx, tx, actor, seed, revision, true)
		if err != nil {
			return err
		}
		if pending.proof == nil {
			return nil
		}
		if _, err := s.applyCrossProjectDateRulePresetsInTransaction(txCtx, access, root, pending.flow, pending.bindings, plans, revisions, nil, true); err != nil {
			return err
		}
		if err := s.applyPendingRecordPlanDateRuleSchedule(txCtx, access, seed, pending, plans, revisions); err != nil {
			return err
		}
		result, err := tx.ExecContext(txCtx, `DELETE FROM record_plan_pending_date_rules
		WHERE tenant_id=$1 AND project_id=$2 AND record_id=$3 AND created_at=$4`, actor.TenantID(), projectID, recordID, pending.proof.Since)
		if err != nil {
			return err
		}
		deleted, err := result.RowsAffected()
		if err != nil {
			return err
		}
		if deleted != 1 {
			return stalePendingRecordPlanDateRules()
		}
		return nil
	})
}

func authorizePendingRecordPlanDateRules(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID string, write bool) (context.Context, error) {
	if _, err := recordAuthorizationContext(tx, actor, projectID, applyPendingRecordPlanDateRulesPermission); err != nil {
		return ctx, err
	}
	return authorizePlanTopologyForCommand(ctx, tx, actor, write, pendingRecordPlanDateRulesAuthorityRequired())
}

func requirePendingRecordPlanDateRuleProjects(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projects []string, write bool) (map[string]int64, error) {
	lock := scheduleProjectRead
	if write {
		lock = scheduleProjectExclusive
	}
	revisions, err := completeScheduleProjectRevisions(ctx, tx, actor, projects, lock)
	if planningmodel.IsProjectCrossProjectDateRuleBindingUnavailable(err) {
		return nil, pendingRecordPlanDateRulesAuthorityRequired()
	}
	return revisions, err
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

func (s *Service) verifyPendingDateRuleBindingEndpoints(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, bindings []ProjectCrossProjectDateRuleBinding, write bool) error {
	checked := make(map[CrossProjectPlanEndpoint]bool, len(bindings))
	for _, binding := range bindings {
		ref := binding.CrossProjectPlanEndpoint
		if checked[ref] {
			continue
		}
		endpoint, valid := planningmodel.ParseActivityEndpoint(ref.ActivityID)
		if !valid {
			return planningmodel.ProjectCrossProjectDateRuleBindingUnavailable()
		}
		form, err := authorizeRecordFormAccess(ctx, tx, actor, ref.ProjectID, "", true)
		if err != nil {
			return err
		}
		if form.revision == 0 {
			return planningmodel.ProjectCrossProjectDateRuleBindingUnavailable()
		}
		access, err := s.loadPlanAccess(ctx, tx, actor, ref.ProjectID)
		if err != nil {
			return err
		}
		access.writing = write
		if err := requireCrossProjectPlanEndpoint(ctx, access, ref.RootRecordID, endpoint); err != nil {
			return err
		}
		root, err := requireRecordPlanScheduleRoot(ctx, access, ref.RootRecordID)
		if err != nil {
			return err
		}
		if endpoint.RecordID != root.ID {
			activity, err := findRecord(ctx, tx, actor.TenantID(), ref.ProjectID, endpoint.RecordID)
			if err != nil {
				return err
			}
			action, err := access.loadRecordActionAccess(ctx, activity.ID)
			if err != nil {
				return err
			}
			if err := action.require(ctx, access, activity, action.policy.Update, write); err != nil {
				return err
			}
		}
		if _, err := loadRecordPlanSettings(ctx, tx, actor.TenantID(), ref.ProjectID, ref.RootRecordID); err != nil {
			return err
		}
		checked[ref] = true
	}
	return nil
}

func (s *Service) loadPendingRecordPlanDateRules(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, seed CrossProjectPlanReference,
	revision planningbiz.PendingDateRuleRevision, write bool,
) (planAccess, workitemmodel.Record, pendingRecordPlanDateRules, error) {
	var pending pendingRecordPlanDateRules
	if _, err := requireCompleteProjectAdmin(ctx, tx, actor, seed.ProjectID, false, pendingRecordPlanDateRulesAuthorityRequired()); err != nil {
		return planAccess{}, workitemmodel.Record{}, pending, err
	}
	access, err := s.loadPlanAccess(ctx, tx, actor, seed.ProjectID)
	if err != nil {
		return access, workitemmodel.Record{}, pending, err
	}
	access.writing = write
	root, err := requireRecordPlanScheduleRoot(ctx, access, seed.RecordID)
	if err != nil {
		return access, root, pending, err
	}
	settings, err := loadRecordPlanSettingsProjection(ctx, tx, actor.TenantID(), seed.ProjectID, seed.RecordID, true)
	if err != nil || settings.PendingDateRules == nil {
		return access, root, pending, err
	}
	pending.proof = settings.PendingDateRules
	if pending.proof.Revision(actor.TenantID(), actorMemberID(actor), seed.ProjectID, seed.RecordID) != revision {
		return access, root, pending, stalePendingRecordPlanDateRules()
	}
	reader, err := access.requireWorkItemNodeReads()
	if err != nil {
		return access, root, pending, err
	}
	flow, err := reader.RecordNodeFlowTx(ctx, tx, actor.TenantID(), seed.ProjectID, seed.RecordID)
	if err != nil {
		return access, root, pending, err
	}
	if flow == nil || flow.NodeFlow == nil || len(flow.NodeFlow.CrossProjectDateRulePresets) == 0 || pending.proof.CurrentBindingRevision == 0 {
		return access, root, pending, pendingRecordPlanDateRulesUnavailable()
	}
	defaults, err := loadProjectCrossProjectDateRuleBindingsTx(ctx, tx, actor.TenantID(), seed.ProjectID)
	if err != nil {
		return access, root, pending, err
	}
	if defaults.Revision != pending.proof.CurrentBindingRevision {
		return access, root, pending, stalePendingRecordPlanDateRules()
	}
	pending.flow = flow.NodeFlow
	pending.defaults = dateRuleDefaultsForWorkflow(defaults.Bindings, pending.proof.CurrentFlowKey)
	pending.bindings = make([]RecordPlanCrossProjectDateRulePresetBinding, 0, len(pending.defaults))
	for _, binding := range pending.defaults {
		pending.bindings = append(pending.bindings, RecordPlanCrossProjectDateRulePresetBinding{
			CrossProjectPlanEndpoint: binding.CrossProjectPlanEndpoint,
			Key:                      binding.Key,
		})
	}
	if _, err := bindCrossProjectDateRulePresets(seed, pending.flow, pending.bindings); err != nil {
		return access, root, pending, pendingRecordPlanDateRulesUnavailable()
	}
	return access, root, pending, nil
}

func (s *Service) discoverPendingRecordPlanDateRuleScope(ctx context.Context, actor planningbiz.Actor, seed CrossProjectPlanReference,
	revision planningbiz.PendingDateRuleRevision,
) ([]CrossProjectPlanReference, []string, error) {
	var plans []CrossProjectPlanReference
	var projects []string
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		txCtx, err := authorizePendingRecordPlanDateRules(ctx, tx, actor, seed.ProjectID, false)
		if err != nil {
			return err
		}
		_, _, pending, err := s.loadPendingRecordPlanDateRules(txCtx, tx, actor, seed, revision, false)
		if err != nil {
			return err
		}
		if pending.proof == nil {
			return nil
		}
		origins := make([]CrossProjectPlanReference, 0, len(pending.bindings)+1)
		origins = append(origins, seed)
		projects = make([]string, 0, len(pending.bindings))
		for _, binding := range pending.bindings {
			origins = append(origins, crossProjectPlanReference(binding.CrossProjectPlanEndpoint))
			projects = append(projects, binding.ProjectID)
		}
		if _, err := requirePendingRecordPlanDateRuleProjects(txCtx, tx, actor, projects, false); err != nil {
			return err
		}
		if err := s.verifyPendingDateRuleBindingEndpoints(txCtx, tx, actor, pending.defaults, false); err != nil {
			return err
		}
		visited := make(map[CrossProjectPlanReference]bool)
		plans = make([]CrossProjectPlanReference, 0, planningmodel.MaxCrossProjectSchedulePlans)
		for _, origin := range origins {
			if visited[origin] {
				continue
			}
			snapshot, err := s.discoverRecordPlanScheduleSnapshot(txCtx, tx, actor, origin)
			if err != nil {
				return err
			}
			for projectID := range snapshot.discoveredProjectRevisions {
				projects = append(projects, projectID)
			}
			for _, part := range snapshot.parts {
				if visited[part.ref] {
					continue
				}
				if len(plans) == planningmodel.MaxCrossProjectSchedulePlans {
					return incompleteRecordPlanScheduleScope()
				}
				visited[part.ref] = true
				plans = append(plans, part.ref)
			}
		}
		slices.SortFunc(plans, compareCrossProjectPlanReferences)
		return nil
	})
	return plans, projects, err
}

func (s *Service) applyPendingRecordPlanDateRuleSchedule(ctx context.Context, access planAccess, seed CrossProjectPlanReference, pending pendingRecordPlanDateRules,
	plans []CrossProjectPlanReference, revisions map[string]int64,
) error {
	rules, err := bindCrossProjectDateRulePresets(seed, pending.flow, pending.bindings)
	if err != nil {
		return err
	}
	snapshot, err := s.loadCrossProjectPlanScheduleSnapshotWithRuleProjectFence(ctx, access.tx, access.actor, revisions, plans, true, true)
	if err != nil {
		return maskCrossProjectPlanDateRuleMissing(err)
	}
	if err := snapshot.planPendingDateRuleTargets(ctx, seed, rules); err != nil {
		return err
	}
	if err := snapshot.validateMilestoneTaskDates(ctx); err != nil {
		return err
	}
	for _, part := range snapshot.parts {
		if len(part.items) == 0 {
			continue
		}
		if err := requireRecordPlanLivePublication(ctx, part.access, part.snapshot.root, part.snapshot.scheduleFlow); err != nil {
			return err
		}
		if _, err := applyRecordPlanSchedule(ctx, part.access, part.configRevision, part.snapshot, part.items); err != nil {
			return err
		}
	}
	return snapshot.validatePendingDateRuleMilestones(ctx)
}

type pendingDateRuleScheduleTargets struct {
	selected          []bool
	fixedIntermediate []bool
	sources           []struct{ start, finish bool }
}

func (targets pendingDateRuleScheduleTargets) requireSourceDates(index int, dates recordPlanDates) error {
	source := targets.sources[index]
	if source.start && dates.start.IsZero() || source.finish && dates.finish.IsZero() {
		return conflict("record_plan_pending_date_rules_source_unscheduled", "请先填写当前日期规则来源活动的排期")
	}
	return nil
}

func (snapshot *crossProjectPlanScheduleSnapshot) planPendingDateRuleTargets(ctx context.Context, seed CrossProjectPlanReference, rules []CrossProjectPlanDateRule) error {
	rows := snapshot.qualifiedRows()
	graph, err := buildRecordPlanScheduleGraph(rows, snapshot.scheduleEdges(), 1)
	if err != nil {
		return err
	}
	targets, err := snapshot.pendingDateRuleTargets(ctx, seed, rows, graph, rules)
	if err != nil {
		return err
	}
	order := recordPlanScheduleOrder(graph)
	if len(order) != len(rows) {
		return incompleteRecordPlanScheduleScope()
	}
	working := newWorkCalendarEvaluator(snapshot.calendar)
	bounds := make([]recordPlanDates, len(rows))
	for _, index := range order {
		row := rows[index]
		dates := pendingDateRuleDates(row)
		item := RecordPlanScheduleItem{}
		if targets.selected[index] {
			item, dates, err = planPendingDateRuleTarget(ctx, working, row, dates, bounds[index])
			if err != nil {
				return err
			}
		}
		if err := targets.requireSourceDates(index, dates); err != nil {
			return err
		}
		for _, next := range graph.neighbors[index] {
			if err := boundPendingDateRuleNeighbor(ctx, working, &bounds[next.index], dates, next,
				targets.selected[next.index], item.Changed || targets.fixedIntermediate[next.index], rows[next.index]); err != nil {
				return err
			}
		}
		if item.Changed {
			if row.Kind == "task" && !row.CanEditTaskDependencies {
				return recordActionForbidden()
			}
			part := &snapshot.parts[snapshot.positions[row.ID]]
			_, item.RowID, _ = strings.Cut(row.ID, "/")
			part.items = append(part.items, item)
		}
	}
	return nil
}

func createRecordDateRuleNodeClosure(edges []configmodel.ProjectNodeEdge, targets map[string]bool) map[string]bool {
	forward := make(map[string][]string)
	backward := make(map[string][]string)
	for _, edge := range edges {
		forward[edge.From] = append(forward[edge.From], edge.To)
		backward[edge.To] = append(backward[edge.To], edge.From)
	}
	walk := func(next map[string][]string) map[string]bool {
		visited := make(map[string]bool, len(targets))
		queue := make([]string, 0, len(targets))
		for id := range targets {
			visited[id] = true
			queue = append(queue, id)
		}
		for head := 0; head < len(queue); head++ {
			for _, id := range next[queue[head]] {
				if !visited[id] {
					visited[id] = true
					queue = append(queue, id)
				}
			}
		}
		return visited
	}
	successors, ancestors := walk(forward), walk(backward)
	for id := range successors {
		if !ancestors[id] {
			delete(successors, id)
		}
	}
	return successors
}

func (snapshot crossProjectPlanScheduleSnapshot) pendingDateRuleTargets(ctx context.Context, seed CrossProjectPlanReference,
	rows []planningbiz.RecordPlanRow, graph recordPlanScheduleGraph, rules []CrossProjectPlanDateRule,
) (pendingDateRuleScheduleTargets, error) {
	targets := pendingDateRuleScheduleTargets{
		selected:          make([]bool, len(rows)),
		fixedIntermediate: make([]bool, len(rows)),
		sources:           make([]struct{ start, finish bool }, len(rows)),
	}
	var localPartIndex int
	localTargets := make(map[string]bool)
	for _, rule := range rules {
		source, _, hasSource := snapshot.locate(rule.Source)
		target, partIndex, hasTarget := snapshot.locate(rule.Target)
		if !hasSource || !hasTarget {
			return pendingDateRuleScheduleTargets{}, incompleteRecordPlanScheduleScope()
		}
		targetIndex := graph.positions[target]
		targets.selected[targetIndex] = true
		if crossProjectPlanReference(rule.Target) == seed && rows[targetIndex].NodeID != "" {
			localPartIndex = partIndex
			localTargets[rows[targetIndex].NodeID] = true
		}
		needed := &targets.sources[graph.positions[source]]
		if rule.SourceDate == "start" {
			needed.start = true
		} else {
			needed.finish = true
		}
	}
	if len(localTargets) < 2 {
		return targets, nil
	}
	part := snapshot.parts[localPartIndex]
	flow := part.snapshot.scheduleFlow
	if flow == nil || flow.NodeFlow == nil {
		return pendingDateRuleScheduleTargets{}, incompleteRecordPlanScheduleScope()
	}
	chain := createRecordDateRuleNodeClosure(flow.NodeFlow.Edges, localTargets)
	var intermediaries []planningmodel.PlanActivityEndpoint
	for _, node := range flow.NodeFlow.Nodes {
		if !chain[node.ID] || localTargets[node.ID] {
			continue
		}
		endpoint := planningmodel.PlanActivityEndpoint{RecordID: seed.RecordID, NodeID: node.ID}
		index, exists := graph.positions[crossProjectScheduleRowID(seed.ProjectID, endpoint.ID())]
		if !exists {
			return pendingDateRuleScheduleTargets{}, incompleteRecordPlanScheduleScope()
		}
		intermediaries = append(intermediaries, endpoint)
		current := pendingDateRuleDates(rows[index])
		switch {
		case current.start.IsZero() && current.finish.IsZero():
			targets.selected[index] = true
		case current.start.IsZero() || current.finish.IsZero():
			return pendingDateRuleScheduleTargets{}, pendingRecordPlanDateRulesScheduleConflict()
		default:
			targets.fixedIntermediate[index] = true
		}
	}
	if len(intermediaries) != 0 {
		if err := part.access.requirePlanActivityEndpoints(ctx, seed.RecordID, intermediaries); err != nil {
			return pendingDateRuleScheduleTargets{}, maskCrossProjectPlanDateRuleMissing(err)
		}
	}
	return targets, nil
}

func pendingDateRuleDates(row planningbiz.RecordPlanRow) recordPlanDates {
	start, finish, _ := row.Schedule.Columns()
	dates := recordPlanDates{}
	dates.finish, _ = time.Parse(time.DateOnly, finish)
	if row.IsMilestone {
		dates.start = dates.finish
	} else {
		dates.start, _ = time.Parse(time.DateOnly, start)
	}
	return dates
}

func scheduleCreateRecordDateRuleNode(ctx context.Context, calendar workCalendarEvaluator, row planningbiz.RecordPlanRow,
	bound recordPlanDates) (RecordPlanScheduleItem, recordPlanDates, error) {
	item := newRecordPlanScheduleItem(row)
	if _, err := prepareRecordPlanCalendarItem(ctx, calendar, &item); err != nil {
		return item, recordPlanDates{}, err
	}
	if currentStart, currentFinish, _ := row.Schedule.Columns(); currentStart != "" || currentFinish != "" {
		if date, err := time.Parse(time.DateOnly, currentStart); err == nil && date.After(bound.start) {
			bound.start = date
		}
		if date, err := time.Parse(time.DateOnly, currentFinish); err == nil && date.After(bound.finish) {
			bound.finish = date
		}
	}
	var err error
	if !bound.finish.IsZero() {
		bound.finish, err = seekRecordPlanWorkday(ctx, calendar, bound.finish, 1, 1)
		if err != nil {
			return item, recordPlanDates{}, err
		}
	}
	if bound.start.IsZero() {
		bound.start, err = seekRecordPlanWorkday(ctx, calendar, bound.finish, -1, item.Workdays)
	} else {
		bound.start, err = seekRecordPlanWorkday(ctx, calendar, bound.start, 1, 1)
	}
	if err != nil {
		return item, recordPlanDates{}, err
	}
	dates, err := scheduleRecordPlanActivity(ctx, calendar, bound, 1, item.Workdays)
	if err == nil {
		setRecordPlanScheduleDates(&item, dates)
	}
	return item, dates, err
}

func planPendingDateRuleTarget(ctx context.Context, working workCalendarEvaluator, row planningbiz.RecordPlanRow, current, bound recordPlanDates,
) (RecordPlanScheduleItem, recordPlanDates, error) {
	if !current.start.IsZero() && !current.finish.IsZero() && current.satisfies(bound, 1) {
		return RecordPlanScheduleItem{}, current, nil
	}
	if current.start.After(bound.start) {
		bound.start = current.start
	}
	if current.finish.After(bound.finish) {
		bound.finish = current.finish
	}
	if bound.start.IsZero() && bound.finish.IsZero() {
		return RecordPlanScheduleItem{}, recordPlanDates{}, pendingRecordPlanDateRulesScheduleConflict()
	}
	if row.IsMilestone {
		day := bound.finish
		if bound.start.After(day) {
			day = bound.start
		}
		day, err := seekRecordPlanWorkday(ctx, working, day, 1, 1)
		if err != nil {
			return RecordPlanScheduleItem{}, recordPlanDates{}, err
		}
		item := newRecordPlanScheduleItem(row)
		dates := recordPlanDates{start: day, finish: day}
		setRecordPlanScheduleDates(&item, dates)
		return item, dates, nil
	}
	return scheduleCreateRecordDateRuleNode(ctx, working, row, bound)
}

func boundPendingDateRuleNeighbor(ctx context.Context, working workCalendarEvaluator, bound *recordPlanDates, source recordPlanDates,
	next recordPlanScheduleNeighbor, selected, changed bool, nextRow planningbiz.RecordPlanRow,
) error {
	if !selected && !changed ||
		next.sourceDate == "start" && source.start.IsZero() ||
		next.sourceDate == "finish" && source.finish.IsZero() {
		return nil
	}
	if selected {
		return boundRecordPlanNeighbor(ctx, working, bound, source, next.recordPlanScheduleConstraint, 1)
	}
	existing := pendingDateRuleDates(nextRow)
	if next.targetDate == "start" && existing.start.IsZero() || next.targetDate == "finish" && existing.finish.IsZero() {
		return nil
	}
	var needed recordPlanDates
	if err := boundRecordPlanNeighbor(ctx, working, &needed, source, next.recordPlanScheduleConstraint, 1); err != nil {
		return err
	}
	if !existing.satisfies(needed, 1) {
		return pendingRecordPlanDateRulesScheduleConflict()
	}
	return nil
}

func pendingRecordPlanDateRulesScheduleConflict() error {
	return conflict("record_plan_pending_date_rules_schedule_conflict", "请先调整受影响的现有活动排期，再应用待办日期规则")
}

func (snapshot crossProjectPlanScheduleSnapshot) validatePendingDateRuleMilestones(ctx context.Context) error {
	for _, part := range snapshot.parts {
		for _, item := range part.items {
			if !item.IsMilestone {
				continue
			}
			endpoint, _ := planningmodel.ParseActivityEndpoint(item.RowID)
			access := part.access
			if err := validateRecordMilestoneDue(ctx, access.tx, access.tenantID(), access.projectID,
				part.ref.RecordID, endpoint.NodeID, item.Schedule.DueDate); err != nil {
				return err
			}
		}
	}
	return nil
}
