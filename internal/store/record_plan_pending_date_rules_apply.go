package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"time"
)

const applyPendingRecordPlanDateRulesPermission = "record_plan.apply_pending_date_rules"

type PendingDateRuleRevision string

func (revision PendingDateRuleRevision) Valid() bool {
	encoding := base64.RawURLEncoding.Strict()
	if len(revision) != encoding.EncodedLen(sha256.Size) {
		return false
	}
	decoded, err := encoding.DecodeString(string(revision))
	return err == nil && len(decoded) == sha256.Size
}

type recordPlanPendingDateRuleProof struct {
	Since                  time.Time
	InitialFlowRevision    int64
	InitialFlowKey         string
	InitialBindingRevision int64
	CurrentFlowRevision    int64
	CurrentFlowKey         string
	CurrentBindingRevision int64
}

func (proof recordPlanPendingDateRuleProof) revision(actor Principal, projectID, recordID string) PendingDateRuleRevision {
	facts := fmt.Sprintf("pending-record-plan-date-rules-v1\x00%s\x00%s\x00%s\x00%s\x00%d\x00%d\x00%s\x00%d\x00%d\x00%s\x00%d",
		actor.TenantID, actor.MemberID, projectID, recordID, proof.Since.UnixMicro(),
		proof.InitialFlowRevision, proof.InitialFlowKey, proof.InitialBindingRevision,
		proof.CurrentFlowRevision, proof.CurrentFlowKey, proof.CurrentBindingRevision)
	digest := sha256.Sum256([]byte(facts))
	return PendingDateRuleRevision(base64.RawURLEncoding.EncodeToString(digest[:]))
}

func pendingRecordPlanDateRulesAuthorityRequired() error {
	return &Error{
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
	proof    *recordPlanPendingDateRuleProof
	flow     *ProjectNodeFlow
	defaults []ProjectCrossProjectDateRuleBinding
	bindings []RecordPlanCrossProjectDateRulePresetBinding
}

func (s *Store) ApplyRecordPlanPendingDateRules(ctx context.Context, actor Principal, projectID, recordID string, revision PendingDateRuleRevision) error {
	ctx = s.withNotificationWriter(ctx)
	if !configIdentifier.MatchString(projectID) || !ValidWorkItemID(recordID) || !revision.Valid() {
		return invalid("invalid_record_plan_pending_date_rules", "请提供有效的项目、工作项和待办日期规则版本")
	}
	seed := CrossProjectPlanReference{ProjectID: projectID, RecordID: recordID}
	plans, projects, err := s.discoverPendingRecordPlanDateRuleScope(ctx, actor, seed, revision)
	if err != nil || len(plans) == 0 {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ctx, err = authorizePendingRecordPlanDateRules(ctx, tx, actor, projectID, true)
	if err != nil {
		return err
	}
	revisions, err := requirePendingRecordPlanDateRuleProjects(ctx, tx, actor, projects, true)
	if err != nil {
		return err
	}
	access, root, pending, err := loadPendingRecordPlanDateRules(ctx, tx, actor, seed, revision, true)
	if err != nil {
		return err
	}
	if pending.proof == nil {
		return tx.Commit()
	}
	if _, err := s.applyCrossProjectDateRulePresetsInTransaction(ctx, access, root, pending.flow, pending.bindings, plans, revisions, nil, true); err != nil {
		return err
	}
	if err := s.applyPendingRecordPlanDateRuleSchedule(ctx, access, seed, pending, plans, revisions); err != nil {
		return err
	}
	result, err := tx.ExecContext(ctx, `DELETE FROM record_plan_pending_date_rules
	WHERE tenant_id=$1 AND project_id=$2 AND record_id=$3 AND created_at=$4`, actor.TenantID, projectID, recordID, pending.proof.Since)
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
	return tx.Commit()
}

func authorizePendingRecordPlanDateRules(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, write bool) (context.Context, error) {
	if _, err := recordAuthorizationContext(tx, actor, projectID, applyPendingRecordPlanDateRulesPermission); err != nil {
		return ctx, err
	}
	return authorizePlanTopologyForCommand(ctx, tx, actor, write, pendingRecordPlanDateRulesAuthorityRequired())
}

func requirePendingRecordPlanDateRuleProjects(ctx context.Context, tx *sql.Tx, actor Principal, projects []string, write bool) (map[string]int64, error) {
	revisions, err := completeScheduleProjectRevisions(ctx, tx, actor, projects, write)
	if isProjectCrossProjectDateRuleBindingUnavailable(err) {
		return nil, pendingRecordPlanDateRulesAuthorityRequired()
	}
	return revisions, err
}

func loadPendingRecordPlanDateRules(ctx context.Context, tx *sql.Tx, actor Principal, seed CrossProjectPlanReference,
	revision PendingDateRuleRevision, write bool,
) (recordAccess, Record, pendingRecordPlanDateRules, error) {
	var pending pendingRecordPlanDateRules
	if _, err := requireCompleteProjectAdmin(ctx, tx, actor, seed.ProjectID, false, pendingRecordPlanDateRulesAuthorityRequired()); err != nil {
		return recordAccess{}, Record{}, pending, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, seed.ProjectID)
	if err != nil {
		return access, Record{}, pending, err
	}
	access.writing = write
	root, err := requireRecordPlanScheduleRoot(ctx, access, seed.RecordID)
	if err != nil {
		return access, root, pending, err
	}
	settings, err := loadRecordPlanSettingsProjection(ctx, tx, actor.TenantID, seed.ProjectID, seed.RecordID, true)
	if err != nil || settings.pendingDateRules == nil {
		return access, root, pending, err
	}
	pending.proof = settings.pendingDateRules
	if pending.proof.revision(actor, seed.ProjectID, seed.RecordID) != revision {
		return access, root, pending, stalePendingRecordPlanDateRules()
	}
	flow, err := recordNodeFlow(ctx, tx, actor.TenantID, seed.ProjectID, seed.RecordID)
	if err != nil {
		return access, root, pending, err
	}
	if flow == nil || flow.NodeFlow == nil || len(flow.NodeFlow.CrossProjectDateRulePresets) == 0 || pending.proof.CurrentBindingRevision == 0 {
		return access, root, pending, pendingRecordPlanDateRulesUnavailable()
	}
	defaults, err := loadProjectCrossProjectDateRuleBindings(ctx, tx, actor.TenantID, seed.ProjectID)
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

func (s *Store) discoverPendingRecordPlanDateRuleScope(ctx context.Context, actor Principal, seed CrossProjectPlanReference,
	revision PendingDateRuleRevision,
) ([]CrossProjectPlanReference, []string, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, nil, err
	}
	defer tx.Rollback()
	ctx, err = authorizePendingRecordPlanDateRules(ctx, tx, actor, seed.ProjectID, false)
	if err != nil {
		return nil, nil, err
	}
	_, _, pending, err := loadPendingRecordPlanDateRules(ctx, tx, actor, seed, revision, false)
	if err != nil {
		return nil, nil, err
	}
	if pending.proof == nil {
		return nil, nil, tx.Commit()
	}
	origins := make([]CrossProjectPlanReference, 0, len(pending.bindings)+1)
	origins = append(origins, seed)
	projects := make([]string, 0, len(pending.bindings))
	for _, binding := range pending.bindings {
		origins = append(origins, crossProjectPlanReference(binding.CrossProjectPlanEndpoint))
		projects = append(projects, binding.ProjectID)
	}
	if _, err := requirePendingRecordPlanDateRuleProjects(ctx, tx, actor, projects, false); err != nil {
		return nil, nil, err
	}
	if _, err := projectCrossProjectDateRuleBindingVersions(ctx, tx, actor, pending.defaults, false); err != nil {
		return nil, nil, err
	}
	visited := make(map[CrossProjectPlanReference]bool)
	plans := make([]CrossProjectPlanReference, 0, maxCrossProjectSchedulePlans)
	for _, origin := range origins {
		if visited[origin] {
			continue
		}
		snapshot, err := s.discoverRecordPlanScheduleSnapshot(ctx, tx, actor, origin)
		if err != nil {
			return nil, nil, err
		}
		// Keep project locks for raw rules even when their endpoints were
		// inactive in this snapshot and did not add an active plan.
		for projectID := range snapshot.discoveredProjectRevisions {
			projects = append(projects, projectID)
		}
		for _, part := range snapshot.parts {
			if visited[part.ref] {
				continue
			}
			if len(plans) == maxCrossProjectSchedulePlans {
				return nil, nil, incompleteRecordPlanScheduleScope()
			}
			visited[part.ref] = true
			plans = append(plans, part.ref)
		}
	}
	slices.SortFunc(plans, compareCrossProjectPlanReferences)
	return plans, projects, tx.Commit()
}

func (s *Store) applyPendingRecordPlanDateRuleSchedule(ctx context.Context, access recordAccess, seed CrossProjectPlanReference, pending pendingRecordPlanDateRules,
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

func (snapshot crossProjectPlanScheduleSnapshot) pendingDateRuleTargets(ctx context.Context, seed CrossProjectPlanReference,
	rows []RecordPlanRow, graph recordPlanScheduleGraph, rules []CrossProjectPlanDateRule,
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
	// Reuse the pinned local chain used at creation. Exact peer targets are
	// allowed above; their older plans never add implicit writable activities.
	chain := createRecordDateRuleNodeClosure(flow.NodeFlow.Edges, localTargets)
	var intermediaries []planActivityEndpoint
	for _, node := range flow.NodeFlow.Nodes {
		if !chain[node.ID] || localTargets[node.ID] {
			continue
		}
		endpoint := planActivityEndpoint{recordID: seed.RecordID, nodeID: node.ID}
		index, exists := graph.positions[crossProjectScheduleRowID(seed.ProjectID, endpoint.id())]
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

func pendingDateRuleDates(row RecordPlanRow) recordPlanDates {
	start, finish, _ := row.Schedule.columns()
	dates := recordPlanDates{}
	dates.finish, _ = time.Parse(time.DateOnly, finish)
	if row.IsMilestone {
		dates.start = dates.finish
	} else {
		dates.start, _ = time.Parse(time.DateOnly, start)
	}
	return dates
}

func planPendingDateRuleTarget(ctx context.Context, working workCalendarEvaluator, row RecordPlanRow, current, bound recordPlanDates,
) (RecordPlanScheduleItem, recordPlanDates, error) {
	// A schedule that already meets each new bound stays exactly as entered.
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
	next recordPlanScheduleNeighbor, selected, changed bool, nextRow RecordPlanRow,
) error {
	if !selected && !changed ||
		next.sourceDate == "start" && source.start.IsZero() ||
		next.sourceDate == "finish" && source.finish.IsZero() {
		return nil
	}
	if selected {
		return boundRecordPlanNeighbor(ctx, working, bound, source, next.recordPlanScheduleConstraint, 1)
	}
	// Existing downstream activities stay untouched. If this change would
	// require moving a dated successor, an administrator must adjust it first.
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
			endpoint, _ := parsePlanActivityEndpoint(item.RowID)
			access := part.access
			if err := validateRecordMilestoneDue(ctx, access.tx, access.actor.TenantID, access.projectID,
				part.ref.RecordID, endpoint.nodeID, item.Schedule.DueDate); err != nil {
				return err
			}
		}
	}
	return nil
}
