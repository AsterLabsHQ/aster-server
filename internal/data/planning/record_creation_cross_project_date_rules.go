package planning

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	planningmodel "github.com/AsterLabsHQ/aster-server/internal/biz/planning/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

const (
	createRecordOperation           = "create_record"
	projectCrossProjectDateRulePeer = "local_to_peer"
)

type createRecordDateRulePlan struct {
	workflowID string
	bindings   []ProjectCrossProjectDateRuleBinding
	projects   []string
	err        error
}

// ProjectIDs implements DateRulePlan.
func (plan createRecordDateRulePlan) ProjectIDs() []string {
	return plan.projects
}

// HasCreateRecordDateRuleDefaultsTx reports whether projectID has any
// cross-project date-rule default bindings configured.
func (s *Service) HasCreateRecordDateRuleDefaultsTx(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID string) (bool, error) {
	return hasCreateRecordDateRuleDefaults(ctx, tx, actor, projectID, "")
}

// LockCreateRecordDateRuleMemberAccountTx locks the calling member's account
// row FOR SHARE before acquiring cross-project date-rule locks.
func (s *Service) LockCreateRecordDateRuleMemberAccountTx(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor) error {
	return lockCreateRecordDateRuleMemberAccount(ctx, tx, actor)
}

// PrepareCreateRecordDateRulePlannerTx loads project bindings and definitions
// once and returns a per-row planner cached by selected workflow ID.
func (s *Service) PrepareCreateRecordDateRulePlannerTx(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID string, revision int64, typeID string) (func(context.Context, workitemmodel.CreateWorkItemInput) workitemmodel.DateRulePlan, error) {
	defaults, err := loadProjectCrossProjectDateRuleBindingsTx(ctx, tx, actor.TenantID(), projectID)
	if err != nil {
		return nil, err
	}
	definition, err := loadProjectDefinitionSnapshot(ctx, tx, actor.TenantID(), projectID, revision)
	if err != nil {
		return nil, err
	}
	kind, err := workitemmodel.ConfiguredProjectType(definition, typeID)
	if err != nil {
		return nil, err
	}
	pipeline := s.effectiveWorkItem(ctx).RecordPipeline
	if pipeline == nil {
		return nil, errors.New("workitem record pipeline is required")
	}
	plans := make(map[string]createRecordDateRulePlan)
	return func(ctx context.Context, input workitemmodel.CreateWorkItemInput) workitemmodel.DateRulePlan {
		values, err := workitemmodel.RecordDefaults(input.Values, definition, kind)
		if err != nil {
			return nil
		}
		routingKey, err := pipeline.ResolveProjectCreateBusinessLineRoutingKeyTx(ctx, tx, actor.TenantID(), projectID, kind.ID, revision, values, input.BusinessLineID, input.SkipBusinessLineDefault, input.ExpectedBusinessLineDirectoryRevision, false)
		if err != nil {
			return nil
		}
		workflowID := selectCreateRecordWorkflowForBusinessLine(kind, input.WorkflowID, values, routingKey)
		if plan, ok := plans[workflowID]; ok {
			return plan
		}
		plan := s.planCreateRecordDateRuleSources(ctx, tx, actor, projectID, workflowID, definition.Workflows, defaults.Bindings)
		plans[workflowID] = plan
		return plan
	}, nil
}

func (s *Service) planCreateRecordDateRules(ctx context.Context, actor planningbiz.Actor, projectID string, input workitemmodel.CreateWorkItemInput, key string) createRecordDateRulePlan {
	if s == nil || s.tx == nil || s.tx.DB() == nil {
		return createRecordDateRulePlan{}
	}
	enabled, err := hasCreateRecordDateRuleDefaults(ctx, s.tx.DB(), actor, projectID, key)
	if err != nil || !enabled {
		return createRecordDateRulePlan{err: err}
	}
	tx, err := s.tx.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return createRecordDateRulePlan{err: err}
	}
	defer tx.Rollback()
	form, err := authorizeRecordFormAccess(ctx, tx, actor, projectID, applicationScopeWorkItemsWrite, true)
	if err != nil || form.revision == 0 {
		return createRecordDateRulePlan{err: err}
	}
	revision := form.revision
	defaults, err := loadProjectCrossProjectDateRuleBindingsTx(ctx, tx, actor.TenantID(), projectID)
	if err != nil || len(defaults.Bindings) == 0 {
		return createRecordDateRulePlan{err: err}
	}
	definition, err := loadProjectDefinitionSnapshot(ctx, tx, actor.TenantID(), projectID, revision)
	if err != nil {
		return createRecordDateRulePlan{err: err}
	}
	kind, err := workitemmodel.ConfiguredProjectType(definition, input.TypeID)
	if err != nil {
		return createRecordDateRulePlan{err: err}
	}
	values, err := workitemmodel.RecordDefaults(input.Values, definition, kind)
	if err != nil {
		return createRecordDateRulePlan{err: err}
	}
	pipeline := s.effectiveWorkItem(ctx).RecordPipeline
	if pipeline == nil {
		return createRecordDateRulePlan{err: errors.New("workitem record pipeline is required")}
	}
	routingKey, err := pipeline.ResolveProjectCreateBusinessLineRoutingKeyTx(ctx, tx, actor.TenantID(), projectID, kind.ID, revision, values, input.BusinessLineID, input.SkipBusinessLineDefault, input.ExpectedBusinessLineDirectoryRevision, false)
	if err != nil {
		return createRecordDateRulePlan{err: err}
	}
	workflowID := selectCreateRecordWorkflowForBusinessLine(kind, input.WorkflowID, values, routingKey)
	return s.planCreateRecordDateRuleSources(ctx, tx, actor, projectID, workflowID, definition.Workflows, defaults.Bindings)
}

func selectCreateRecordWorkflowForBusinessLine(kind configmodel.ProjectWorkItemType, explicit string, values map[string]json.RawMessage, businessLineKey string) string {
	if explicit != "" {
		return explicit
	}
	for _, rule := range kind.WorkflowSelectionRules {
		if (rule.BusinessLineKey != "" || len(rule.Conditions) != 0) &&
			workitemmodel.RecordCreationRuleMatches(rule.Conditions, rule.BusinessLineKey, businessLineKey, values) {
			return rule.WorkflowID
		}
	}
	return kind.DefaultWorkflowID
}

type createRecordDateRuleReader interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

func hasCreateRecordDateRuleDefaults(ctx context.Context, reader createRecordDateRuleReader, actor planningbiz.Actor, projectID, key string) (bool, error) {
	// The write transaction rechecks the selected pinned workflow, defaults and
	// every needed current read permission. This probe only skips empty preflights.
	const hasDefaultsSQL = `SELECT EXISTS (SELECT 1 FROM project_cross_project_date_rule_bindings
		WHERE (tenant_id, project_id)=($1,$2) AND bindings <> '[]'::jsonb)`
	wiActor := workItemActorFromPlanning(actor)
	scope := workitemmodel.NewIdempotencyReceiptScope(wiActor, projectID, createRecordOperation, key)
	var row *sql.Row
	switch {
	case key == "":
		row = reader.QueryRowContext(ctx, hasDefaultsSQL, scope.TenantID, scope.ProjectID)
	case scope.InstallationID != "":
		row = reader.QueryRowContext(ctx, hasDefaultsSQL+` AND NOT EXISTS (`+workitemtx.IdempotencyReceiptExistsSQL+workitemtx.InstallationReceiptSQL+`)`,
			scope.TenantID, scope.ProjectID, scope.Operation, scope.Key, scope.InstallationID)
	default:
		row = reader.QueryRowContext(ctx, hasDefaultsSQL+` AND NOT EXISTS (`+workitemtx.IdempotencyReceiptExistsSQL+workitemtx.MemberProjectReceiptSQL+`)`,
			scope.TenantID, scope.ProjectID, scope.Operation, scope.Key, scope.MemberID)
	}
	var enabled bool
	err := row.Scan(&enabled)
	return enabled, err
}

func (s *Service) planCreateRecordDateRuleSources(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, projectID, workflowID string,
	workflows []configmodel.ProjectWorkflow, defaults []ProjectCrossProjectDateRuleBinding,
) createRecordDateRulePlan {
	index := slices.IndexFunc(workflows, func(workflow configmodel.ProjectWorkflow) bool { return workflow.ID == workflowID })
	if index < 0 || workflows[index].NodeFlow == nil || len(workflows[index].NodeFlow.CrossProjectDateRulePresets) == 0 {
		return createRecordDateRulePlan{}
	}
	plan := createRecordDateRulePlan{workflowID: workflowID, bindings: dateRuleDefaultsForWorkflow(defaults, workflowID)}
	presets := workflows[index].NodeFlow.CrossProjectDateRulePresets
	if len(plan.bindings) == 0 || slices.ContainsFunc(presets, func(preset configmodel.ProjectCrossProjectDateRulePreset) bool {
		return preset.Direction == projectCrossProjectDateRulePeer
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
	dates, err := s.readCreateRecordDateRuleSources(ctx, tx, actor, sources, false)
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

func lockCreateRecordDateRuleMemberAccount(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor) error {
	if actor.IsApplication() {
		return nil
	}
	// The tenant directory is already held. Freeze member binding and global
	// account suspension before the project admission rechecks activity.
	return authzread.ShareMemberIdentities(ctx, tx, actor.TenantID(), actor.MemberID())
}

func (s *Service) applyCreateRecordDateRules(ctx context.Context, access planAccess, record *workitemmodel.Record, flow *workitemmodel.RecordFlowSnapshot,
	plan createRecordDateRulePlan, peersLocked bool) error {
	if flow == nil || flow.NodeFlow == nil || len(flow.NodeFlow.CrossProjectDateRulePresets) == 0 {
		return nil
	}
	tx, actor, projectID := access.tx, access.actor, access.projectID
	defaults, err := loadProjectCrossProjectDateRuleBindingsTx(ctx, tx, actor.TenantID(), projectID)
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
		return markRecordCreateDateRulesPendingTx(ctx, tx, actor.TenantID(), projectID, record.ID)
	}
	seed := CrossProjectPlanReference{ProjectID: projectID, RecordID: record.ID}
	bindings := make([]RecordPlanCrossProjectDateRulePresetBinding, 0, len(current))
	for _, binding := range current {
		bindings = append(bindings, RecordPlanCrossProjectDateRulePresetBinding{Key: binding.Key, CrossProjectPlanEndpoint: binding.CrossProjectPlanEndpoint})
	}
	rules, err := bindCrossProjectDateRulePresets(seed, flow.NodeFlow, bindings)
	if isCreateRecordDateRuleUnavailable(err) {
		return markRecordCreateDateRulesPendingTx(ctx, tx, actor.TenantID(), projectID, record.ID)
	}
	if err != nil {
		return err
	}
	settings, items, ready, err := s.prepareCreateRecordDateRuleSchedule(ctx, access, *record, flow.NodeFlow, rules, plan.projects)
	if err != nil && !isCreateRecordDateRuleUnavailable(err) {
		return err
	}
	if err != nil || !ready {
		return markRecordCreateDateRulesPendingTx(ctx, tx, actor.TenantID(), projectID, record.ID)
	}

	// All edges point into this new record. The creation pipeline has only
	// minted local relations and tasks so far. No preexisting plan edge can
	// leave this fresh root, and the old external graph is not an input.
	changes, err := stageCrossProjectDateRulePresets(ctx, access, rules)
	if err != nil {
		return err
	}
	if len(changes) != 0 {
		current, err := findRecord(ctx, tx, actor.TenantID(), projectID, record.ID)
		if err != nil {
			return err
		}
		current.TaskTemplateApplication = record.TaskTemplateApplication
		*record = current
		if err := bumpPlanDependencyRevision(ctx, access, record); err != nil {
			return err
		}
		for _, change := range changes {
			if err := appendCrossProjectPlanDateRuleEvent(ctx, access, *record, change.Input, "set", *change.Input.OffsetWorkdays); err != nil {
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
	var domain *errs.Error
	return errors.As(err, &domain) && domain.Status < 500
}

type createRecordDateSource struct {
	endpoint CrossProjectPlanEndpoint
	date     string
}

type createRecordDateSchedule struct {
	rows     []planningbiz.RecordPlanRow
	items    []RecordPlanScheduleItem
	calendar planningbiz.TenantWorkCalendar
}

func (s *Service) prepareCreateRecordDateRuleSchedule(ctx context.Context, access planAccess, record workitemmodel.Record, flow *configmodel.ProjectNodeFlow,
	rules []CrossProjectPlanDateRule, lockedProjects []string) (planningbiz.RecordPlanSettings, createRecordDateSchedule, bool, error) {
	targets := make(map[string]bool)
	for _, rule := range rules {
		node, valid := planningmodel.ParseActivityEndpoint(rule.Target.ActivityID)
		if !valid || rule.Target.ProjectID != access.projectID || rule.Target.RootRecordID != record.ID ||
			node.RecordID != record.ID || node.NodeID == "" || !slices.Contains(lockedProjects, rule.Source.ProjectID) {
			return planningbiz.RecordPlanSettings{}, createRecordDateSchedule{}, false, nil
		}
		targets[node.NodeID] = true
	}
	settings, err := loadRecordPlanSettings(ctx, access.tx, access.tenantID(), access.projectID, record.ID)
	if err != nil {
		return planningbiz.RecordPlanSettings{}, createRecordDateSchedule{}, false, err
	}
	plan := createRecordDateSchedule{}
	needed := createRecordDateRuleNodeClosure(flow.Edges, targets)
	activities, err := createRecordDateRuleNodeRows(ctx, access, record, settings)
	if err != nil {
		return planningbiz.RecordPlanSettings{}, createRecordDateSchedule{}, false, err
	}
	includedRows := make(map[string]bool, len(needed))
	for _, row := range activities {
		if !needed[row.NodeID] {
			continue
		}
		// A milestone deadline constrains its bound tasks. Do not make the
		// optional create-time calculation depend on unseen task dates.
		if !row.NodeScheduleVisible || row.IsMilestone {
			return planningbiz.RecordPlanSettings{}, createRecordDateSchedule{}, false, nil
		}
		includedRows[row.ID] = true
		plan.rows = append(plan.rows, row)
	}
	if len(plan.rows) != len(needed) {
		return planningbiz.RecordPlanSettings{}, createRecordDateSchedule{}, false, nil
	}
	for index := range plan.rows {
		plan.rows[index].PredecessorIDs = slices.DeleteFunc(plan.rows[index].PredecessorIDs, func(id string) bool { return !includedRows[id] })
	}
	plan.calendar, err = loadTenantWorkCalendarTx(ctx, access.tx, access.tenantID())
	if err != nil {
		return planningbiz.RecordPlanSettings{}, createRecordDateSchedule{}, false, err
	}
	request := make([]createRecordDateSource, 0, len(rules))
	for _, rule := range rules {
		request = append(request, createRecordDateSource{endpoint: rule.Source, date: rule.SourceDate})
	}
	sources, err := s.readCreateRecordDateRuleSources(ctx, access.tx, access.actor, request, true)
	if err != nil || sources == nil {
		return planningbiz.RecordPlanSettings{}, createRecordDateSchedule{}, false, err
	}
	plan.items, err = calculateCreateRecordDateRuleNodes(ctx, plan.calendar, plan.rows, rules, sources)
	return settings, plan, err == nil, err
}

func (s *Service) readCreateRecordDateRuleSources(ctx context.Context, tx *sql.Tx, actor planningbiz.Actor, requested []createRecordDateSource, fenced bool,
) (map[createRecordDateSource]time.Time, error) {
	sources := make(map[createRecordDateSource]time.Time, len(requested))
	peerAccess := make(map[string]planAccess)
	for _, key := range requested {
		if _, loaded := sources[key]; loaded {
			continue
		}
		projectID := key.endpoint.ProjectID
		peer, ok := peerAccess[projectID]
		if !ok {
			var err error
			peer, _, err = s.authorizePlanRecordRead(ctx, tx, actor, projectID, "record_plan.read")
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

func createRecordDateRuleNodeRows(ctx context.Context, access planAccess, record workitemmodel.Record,
	settings planningbiz.RecordPlanSettings) ([]planningbiz.RecordPlanRow, error) {
	rows, flow, err := projectRecordPlanActivities(ctx, access, record, settings)
	if err != nil || flow == nil || flow.NodeFlow == nil {
		return nil, err
	}
	if err := projectRecordPlanNodeDateAccess(ctx, access, record, *flow, rows); err != nil {
		return nil, err
	}
	return rows, nil
}

func readCreateRecordDateRuleSource(ctx context.Context, access planAccess, key createRecordDateSource) (time.Time, error) {
	ref := key.endpoint
	endpoint, valid := planningmodel.ParseActivityEndpoint(ref.ActivityID)
	if !valid {
		return time.Time{}, missingCrossProjectPlanDateRule()
	}
	if err := requireCrossProjectPlanEndpoint(ctx, access, ref.RootRecordID, endpoint); err != nil {
		return time.Time{}, err
	}
	tenantID, projectID := access.tenantID(), access.projectID
	if err := requireCrossProjectMilestoneRuleDate(ctx, access, projectID, endpoint, key.date); err != nil {
		return time.Time{}, err
	}
	var date string
	if endpoint.NodeID == "" {
		err := access.tx.QueryRowContext(ctx, `SELECT COALESCE(to_char(CASE WHEN $4='start'
			THEN planned_start_date ELSE planned_due_date END,'YYYY-MM-DD'),'')
			FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3) AND archived_at IS NULL AND deleted_at IS NULL`,
			tenantID, projectID, endpoint.RecordID, key.date).Scan(&date)
		if errors.Is(err, sql.ErrNoRows) {
			return time.Time{}, nil
		}
		if err != nil {
			return time.Time{}, err
		}
	} else {
		record, err := findRecord(ctx, access.tx, tenantID, projectID, endpoint.RecordID)
		if err != nil {
			return time.Time{}, err
		}
		settings, err := loadRecordPlanSettings(ctx, access.tx, tenantID, projectID, endpoint.RecordID)
		if err != nil {
			return time.Time{}, err
		}
		rows, err := createRecordDateRuleNodeRows(ctx, access, record, settings)
		if err != nil {
			return time.Time{}, err
		}
		for _, node := range rows {
			if node.NodeID == endpoint.NodeID && node.NodeScheduleVisible && node.Schedule != nil {
				date = node.Schedule.DueDate
				if key.date == "start" {
					date = node.Schedule.StartDate
				}
				break
			}
		}
	}
	if date == "" || !planningbiz.ValidScheduleDate(date) {
		return time.Time{}, nil
	}
	return time.Parse(time.DateOnly, date)
}

func calculateCreateRecordDateRuleNodes(ctx context.Context, calendar planningbiz.TenantWorkCalendar, rows []planningbiz.RecordPlanRow,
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
		edge := recordPlanScheduleEdge{From: rule.Source.ActivityID, To: rule.Target.ActivityID, Rule: &planningbiz.RecordPlanDateRule{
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
