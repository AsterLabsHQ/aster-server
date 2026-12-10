package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"time"
)

type createRecordDateRulePlan struct {
	workflowID string
	bindings   []ProjectCrossProjectDateRuleBinding
	projects   []string
	err        error
}

func (s *Store) planCreateRecordDateRules(ctx context.Context, actor Principal, projectID string, input CreateRecordInput, key string) createRecordDateRulePlan {
	enabled, err := hasCreateRecordDateRuleDefaults(ctx, s.db, actor, projectID, key)
	if err != nil || !enabled {
		return createRecordDateRulePlan{err: err}
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return createRecordDateRulePlan{err: err}
	}
	defer tx.Rollback()
	revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
	if err != nil || revision == 0 {
		return createRecordDateRulePlan{err: err}
	}
	defaults, err := loadProjectCrossProjectDateRuleBindings(ctx, tx, actor.TenantID, projectID)
	if err != nil || len(defaults.Bindings) == 0 {
		return createRecordDateRulePlan{err: err}
	}
	definition, err := loadProjectDefinition(ctx, tx, actor.TenantID, projectID, revision)
	if err != nil {
		return createRecordDateRulePlan{err: err}
	}
	kind, err := configuredProjectType(definition, input.TypeID)
	if err != nil {
		return createRecordDateRulePlan{err: err}
	}
	values, err := recordDefaults(input.Values, definition, kind)
	if err != nil {
		return createRecordDateRulePlan{err: err}
	}
	selection, err := resolveProjectCreateBusinessLine(ctx, tx, actor.TenantID, projectID, kind.BusinessLineForm, values, input.businessLineChoice(), false)
	if err != nil {
		return createRecordDateRulePlan{err: err}
	}
	workflowID := selectRecordCreationWorkflowForBusinessLine(kind, input.WorkflowID, values, selection.routingKey)
	return planCreateRecordDateRuleSources(ctx, tx, actor, projectID, workflowID, definition.Workflows, defaults.Bindings)
}

type createRecordDateRuleReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func hasCreateRecordDateRuleDefaults(ctx context.Context, reader createRecordDateRuleReader, actor Principal, projectID, key string) (bool, error) {
	// The write transaction rechecks the selected pinned workflow, defaults and
	// every needed current read permission. This probe only skips empty preflights.
	const hasDefaultsSQL = `SELECT EXISTS (SELECT 1 FROM project_cross_project_date_rule_bindings
		WHERE (tenant_id, project_id)=($1,$2) AND bindings <> '[]'::jsonb)`
	scope := newIdempotencyReceiptScope(actor, projectID, createRecordOperation, key)
	var row *sql.Row
	switch {
	case key == "":
		row = reader.QueryRowContext(ctx, hasDefaultsSQL, scope.TenantID, scope.ProjectID)
	case scope.InstallationID != "":
		row = reader.QueryRowContext(ctx, hasDefaultsSQL+` AND NOT EXISTS (`+idempotencyReceiptExistsSQL+installationReceiptSQL+`)`,
			scope.TenantID, scope.ProjectID, scope.Operation, scope.Key, scope.InstallationID)
	default:
		row = reader.QueryRowContext(ctx, hasDefaultsSQL+` AND NOT EXISTS (`+idempotencyReceiptExistsSQL+memberProjectReceiptSQL+`)`,
			scope.TenantID, scope.ProjectID, scope.Operation, scope.Key, scope.MemberID)
	}
	var enabled bool
	err := row.Scan(&enabled)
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

func planCreateRecordDateRuleSources(ctx context.Context, tx *sql.Tx, actor Principal, projectID, workflowID string,
	workflows []ProjectWorkflow, defaults []ProjectCrossProjectDateRuleBinding,
) createRecordDateRulePlan {
	index := slices.IndexFunc(workflows, func(workflow ProjectWorkflow) bool { return workflow.ID == workflowID })
	if index < 0 || workflows[index].NodeFlow == nil || len(workflows[index].NodeFlow.CrossProjectDateRulePresets) == 0 {
		return createRecordDateRulePlan{}
	}
	plan := createRecordDateRulePlan{workflowID: workflowID, bindings: dateRuleDefaultsForWorkflow(defaults, workflowID)}
	presets := workflows[index].NodeFlow.CrossProjectDateRulePresets
	if len(plan.bindings) == 0 || slices.ContainsFunc(presets, func(preset ProjectCrossProjectDateRulePreset) bool {
		return preset.Direction == projectCrossProjectDateRuleLocalToPeer
	}) {
		// Creation may only initialize the new work item. A batch containing
		// outgoing rules waits for the administrator's explicit command.
		return plan
	}
	bindings := indexBy(plan.bindings, func(binding ProjectCrossProjectDateRuleBinding) string { return binding.Key })
	sources := make([]createRecordDateSource, 0, len(presets))
	for _, preset := range presets {
		binding, ok := bindings[preset.PeerKey]
		if !ok || binding.ProjectID == projectID {
			return plan
		}
		sources = append(sources, createRecordDateSource{endpoint: binding.CrossProjectPlanEndpoint, date: preset.SourceDate})
	}
	// An unreadable endpoint never contributes even its project lock. A
	// project viewer may still be unable to read a bound record or node.
	dates, err := readCreateRecordDateRuleSources(ctx, tx, actor, sources, false)
	if err != nil || dates == nil {
		plan.err = err
		return plan
	}
	for source := range dates {
		plan.projects = append(plan.projects, source.endpoint.ProjectID)
	}
	slices.Sort(plan.projects)
	plan.projects = slices.Compact(plan.projects)
	return plan
}

func lockCreateRecordDateRuleMemberAccount(ctx context.Context, tx *sql.Tx, actor Principal) error {
	if actor.IsApplication() {
		return nil
	}
	// The tenant directory is already held. Freeze global account suspension
	// before any project locks, then the project admission rechecks activity.
	_, err := tx.ExecContext(ctx, `SELECT account.id
		FROM tenant_members member JOIN users account ON account.id=member.user_id
		WHERE (member.tenant_id,member.id)=($1,$2) FOR SHARE OF account`, actor.TenantID, actor.MemberID)
	return err
}

func (s *Store) applyCreateRecordDateRules(ctx context.Context, access recordAccess, record *Record, flow *recordFlowSnapshot,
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
		return nil
	}
	if plan.err != nil && !isCreateRecordDateRuleUnavailable(plan.err) {
		return plan.err
	}
	if plan.workflowID != record.WorkflowID || !slices.Equal(plan.bindings, current) || !peersLocked || len(plan.projects) == 0 {
		return markRecordCreateDateRulesPending(ctx, access, *record)
	}
	seed := CrossProjectPlanReference{ProjectID: projectID, RecordID: record.ID}
	bindings := make([]RecordPlanCrossProjectDateRulePresetBinding, 0, len(current))
	for _, binding := range current {
		bindings = append(bindings, RecordPlanCrossProjectDateRulePresetBinding{Key: binding.Key, CrossProjectPlanEndpoint: binding.CrossProjectPlanEndpoint})
	}
	rules, err := bindCrossProjectDateRulePresets(ctx, seed, flow.NodeFlow, bindings)
	if isCreateRecordDateRuleUnavailable(err) {
		return markRecordCreateDateRulesPending(ctx, access, *record)
	}
	if err != nil {
		return err
	}
	settings, items, ready, err := s.prepareCreateRecordDateRuleSchedule(ctx, access, *record, flow.NodeFlow, rules, plan.projects)
	if err != nil && !isCreateRecordDateRuleUnavailable(err) {
		return err
	}
	if err != nil || !ready {
		return markRecordCreateDateRulesPending(ctx, access, *record)
	}

	// All edges point into this new record. The creation pipeline has only
	// minted local relations and tasks so far. No preexisting plan edge can
	// leave this fresh root, and the old external graph is not an input.
	changes, err := stageCrossProjectDateRulePresets(ctx, tx, actor.TenantID, rules)
	if err != nil {
		return err
	}
	if len(changes) != 0 {
		current, err := findRecord(ctx, tx, actor.TenantID, projectID, record.ID)
		if err != nil {
			return err
		}
		current.TaskTemplateApplication = record.TaskTemplateApplication
		*record = current
		if err := bumpPlanDependencyRevision(ctx, tx, actor.TenantID, projectID, record); err != nil {
			return err
		}
		for _, change := range changes {
			if err := appendCrossProjectPlanDateRuleEvent(ctx, tx, actor, projectID, *record, change.input, "set", *change.input.OffsetWorkdays); err != nil {
				return err
			}
		}
	}
	_, err = applyRecordPlanSchedule(ctx, access, 0, recordPlanScheduleSnapshot{
		root: *record, settings: settings, rows: items.rows, calendar: items.calendar,
	}, items.items)
	return err
}

func isCreateRecordDateRuleUnavailable(err error) bool {
	var domain *Error
	return errors.As(err, &domain) && domain.Status < 500
}

type createRecordDateSource struct {
	endpoint CrossProjectPlanEndpoint
	date     string
}

type createRecordDateSchedule struct {
	rows     []RecordPlanRow
	items    []RecordPlanScheduleItem
	calendar TenantWorkCalendar
}

func (s *Store) prepareCreateRecordDateRuleSchedule(ctx context.Context, access recordAccess, record Record, flow *ProjectNodeFlow,
	rules []CrossProjectPlanDateRule, lockedProjects []string) (RecordPlanSettings, createRecordDateSchedule, bool, error) {
	targets := make(map[string]bool)
	for _, rule := range rules {
		node, valid := parsePlanActivityEndpoint(rule.Target.ActivityID)
		if !valid || rule.Target.ProjectID != access.projectID || rule.Target.RootRecordID != record.ID ||
			node.recordID != record.ID || node.nodeID == "" || !slices.Contains(lockedProjects, rule.Source.ProjectID) {
			return RecordPlanSettings{}, createRecordDateSchedule{}, false, nil
		}
		targets[node.nodeID] = true
	}
	settings, err := loadRecordPlanSettings(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID)
	if err != nil {
		return RecordPlanSettings{}, createRecordDateSchedule{}, false, err
	}
	plan := createRecordDateSchedule{}
	needed := createRecordDateRuleNodeClosure(flow.Edges, targets)
	activities, err := createRecordDateRuleNodeRows(ctx, access, record, settings)
	if err != nil {
		return RecordPlanSettings{}, createRecordDateSchedule{}, false, err
	}
	includedRows := make(map[string]bool, len(needed))
	for _, row := range activities {
		if !needed[row.NodeID] {
			continue
		}
		// A milestone deadline constrains its bound tasks. Do not make the
		// optional create-time calculation depend on unseen task dates.
		if !row.nodeScheduleVisible || row.IsMilestone {
			return RecordPlanSettings{}, createRecordDateSchedule{}, false, nil
		}
		includedRows[row.ID] = true
		plan.rows = append(plan.rows, row)
	}
	if len(plan.rows) != len(needed) {
		return RecordPlanSettings{}, createRecordDateSchedule{}, false, nil
	}
	for index := range plan.rows {
		plan.rows[index].PredecessorIDs = slices.DeleteFunc(plan.rows[index].PredecessorIDs, func(id string) bool { return !includedRows[id] })
	}
	plan.calendar, err = s.loadTenantWorkCalendar(ctx, access.tx, access.actor.TenantID)
	if err != nil {
		return RecordPlanSettings{}, createRecordDateSchedule{}, false, err
	}
	request := make([]createRecordDateSource, 0, len(rules))
	for _, rule := range rules {
		request = append(request, createRecordDateSource{endpoint: rule.Source, date: rule.SourceDate})
	}
	sources, err := readCreateRecordDateRuleSources(ctx, access.tx, access.actor, request, true)
	if err != nil || sources == nil {
		return RecordPlanSettings{}, createRecordDateSchedule{}, false, err
	}
	plan.items, err = calculateCreateRecordDateRuleNodes(ctx, plan.calendar, plan.rows, rules, sources)
	return settings, plan, err == nil, err
}

func readCreateRecordDateRuleSources(ctx context.Context, tx *sql.Tx, actor Principal, requested []createRecordDateSource, fenced bool,
) (map[createRecordDateSource]time.Time, error) {
	sources := make(map[createRecordDateSource]time.Time, len(requested))
	peerAccess := make(map[string]recordAccess)
	for _, key := range requested {
		if _, loaded := sources[key]; loaded {
			continue
		}
		projectID := key.endpoint.ProjectID
		peer, ok := peerAccess[projectID]
		if !ok {
			var err error
			peer, _, err = authorizePlanRecordRead(ctx, tx, actor, projectID, "record_plan.read")
			if err != nil {
				return nil, err
			}
			// Reuse the write transaction's visibility fences without
			// granting the actor a write action in the source project.
			peer.writing = fenced
			peerAccess[projectID] = peer
		}
		date, err := readCreateRecordDateRuleSource(ctx, peer, key)
		if err != nil || date.IsZero() {
			return nil, err
		}
		sources[key] = date
	}
	return sources, nil
}

// The pinned flow already projects these node and predecessor IDs in /plan.
// Include an intermediary only when it joins two explicit preset targets.
// Production links, external dependencies, and arbitrary local tasks are not
// inputs to creation; this calculation has no need to discover their graph.
func createRecordDateRuleNodeClosure(edges []ProjectNodeEdge, targets map[string]bool) map[string]bool {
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

func createRecordDateRuleNodeRows(ctx context.Context, access recordAccess, record Record,
	settings RecordPlanSettings) ([]RecordPlanRow, error) {
	rows, flow, err := projectRecordPlanActivities(ctx, access, record, settings)
	if err != nil || flow == nil || flow.NodeFlow == nil {
		return nil, err
	}
	if err := projectRecordPlanNodeDateAccess(ctx, access, record, *flow, rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func readCreateRecordDateRuleSource(ctx context.Context, access recordAccess, key createRecordDateSource) (time.Time, error) {
	ref := key.endpoint
	endpoint, valid := parsePlanActivityEndpoint(ref.ActivityID)
	if !valid {
		return time.Time{}, missingCrossProjectPlanDateRule()
	}
	if err := requireCrossProjectPlanEndpoint(ctx, access, ref.RootRecordID, endpoint); err != nil {
		return time.Time{}, err
	}
	tenantID, projectID := access.actor.TenantID, access.projectID
	if err := requireCrossProjectMilestoneRuleDate(ctx, access.tx, tenantID, projectID, endpoint, key.date); err != nil {
		return time.Time{}, err
	}
	var date string
	if endpoint.nodeID == "" {
		err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(to_char(CASE WHEN $4='start'
			THEN planned_start_date ELSE planned_due_date END,'YYYY-MM-DD'),'')
			FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3) AND archived_at IS NULL AND deleted_at IS NULL`,
			tenantID, projectID, endpoint.recordID, key.date).Scan(&date)
		if errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, nil
		}
		if err != nil {
			return time.Time{}, err
		}
	} else {
		record, err := findRecord(ctx, access.tx, tenantID, projectID, endpoint.recordID)
		if err != nil {
			return time.Time{}, err
		}
		settings, err := loadRecordPlanSettings(ctx, access.tx, tenantID, projectID, endpoint.recordID)
		if err != nil {
			return time.Time{}, err
		}
		rows, err := createRecordDateRuleNodeRows(ctx, access, record, settings)
		if err != nil {
			return time.Time{}, err
		}
		for _, node := range rows {
			if node.NodeID == endpoint.nodeID && node.nodeScheduleVisible && node.Schedule != nil {
				date = node.Schedule.DueDate
				if key.date == "start" {
					date = node.Schedule.StartDate
				}
				break
			}
		}
	}
	if date == "" || !validScheduleDate(date) {
		return time.Time{}, nil
	}
	return time.Parse(time.DateOnly, date)
}

func calculateCreateRecordDateRuleNodes(ctx context.Context, calendar TenantWorkCalendar, rows []RecordPlanRow,
	rules []CrossProjectPlanDateRule, sources map[createRecordDateSource]time.Time) ([]RecordPlanScheduleItem, error) {
	working := newWorkCalendarEvaluator(calendar)
	graph, err := buildRecordPlanScheduleGraph(rows, intrinsicRecordPlanScheduleEdges("", rows), 1)
	if err != nil {
		return nil, err
	}
	bounds := make([]recordPlanDates, len(rows))
	for _, rule := range rules {
		source := sources[createRecordDateSource{endpoint: rule.Source, date: rule.SourceDate}]
		target, exists := graph.positions[rule.Target.ActivityID]
		if !exists || source.IsZero() {
			return nil, missingCrossProjectPlanDateRule()
		}
		edge := recordPlanScheduleEdge{From: rule.Source.ActivityID, To: rule.Target.ActivityID, Rule: &RecordPlanDateRule{
			SourceRowID: rule.Source.ActivityID, TargetRowID: rule.Target.ActivityID,
			SourceDate: rule.SourceDate, TargetDate: rule.TargetDate, OffsetWorkdays: rule.OffsetWorkdays,
		}}
		constraint, valid := edge.constraint()
		if !valid {
			return nil, missingCrossProjectPlanDateRule()
		}
		if err := boundRecordPlanNeighbor(ctx, working, &bounds[target], recordPlanDates{start: source, finish: source}, constraint, 1); err != nil {
			return nil, err
		}
	}
	items := make([]RecordPlanScheduleItem, len(rows))
	var queue []int
	for index, count := range graph.incoming {
		if count == 0 {
			queue = append(queue, index)
		}
	}
	for head := 0; head < len(queue); head++ {
		index := queue[head]
		item, dates, err := scheduleCreateRecordDateRuleNode(ctx, working, rows[index], bounds[index])
		if err != nil {
			return nil, err
		}
		items[index] = item
		for _, neighbor := range graph.neighbors[index] {
			if err := boundRecordPlanNeighbor(ctx, working, &bounds[neighbor.index], dates, neighbor.recordPlanScheduleConstraint, 1); err != nil {
				return nil, err
			}
			graph.incoming[neighbor.index]--
			if graph.incoming[neighbor.index] == 0 {
				queue = append(queue, neighbor.index)
			}
		}
	}
	if len(queue) != len(rows) {
		return nil, missingCrossProjectPlanDateRule()
	}
	return items, nil
}

func scheduleCreateRecordDateRuleNode(ctx context.Context, calendar workCalendarEvaluator, row RecordPlanRow,
	bound recordPlanDates) (RecordPlanScheduleItem, recordPlanDates, error) {
	item := newRecordPlanScheduleItem(row)
	if _, err := prepareRecordPlanCalendarItem(ctx, calendar, &item); err != nil {
		return item, recordPlanDates{}, err
	}
	if currentStart, currentFinish, _ := row.Schedule.columns(); currentStart != "" || currentFinish != "" {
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
