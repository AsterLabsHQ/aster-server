package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"time"

	"ones.local/backend/internal/authzsql"
	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/definitionkit/configmodel"
	"ones.local/backend/internal/planningkit"
)

var (
	errMissingPlanningCoreWriter     = errors.New("planning core writer is required")
	defaultTestPlanningWriter        planningkit.Writer
	defaultTestPlanningWriterFactory func(*Store) planningkit.Writer
)

// WithPlanningWriter injects transaction-bound planning write/read contracts
// owned by domain/planning into legacy Store write transactions.
func WithPlanningWriter(writer planningkit.Writer) StoreOption {
	return func(s *Store) { s.planningWriter = writer }
}

// BindPlanningWriter attaches domain/planning's transaction-bound contracts to
// this Store so Phase 2/3 draft, cross-project, schedule, and workitem-hook
// paths call forward into internal/domain/planning with zero local writes.
func (s *Store) BindPlanningWriter(writer planningkit.Writer) {
	if s != nil && writer.PlanCore != nil {
		s.planningWriter = writer
	}
}

func (s *Store) withPlanningWriter(ctx context.Context) context.Context {
	writer := defaultTestPlanningWriter
	if current := planningkit.WriterFrom(ctx); current.PlanCore != nil {
		writer = current
	}
	if s != nil {
		if s.planningWriter.PlanCore != nil {
			writer = s.planningWriter
		} else if writer.PlanCore == nil && defaultTestPlanningWriterFactory != nil {
			writer = defaultTestPlanningWriterFactory(s)
		}
	}
	if writer.PlanCore == nil {
		return ctx
	}
	return planningkit.WithWriter(ctx, writer)
}

func planCoreWriterFrom(ctx context.Context) (planningkit.PlanCoreWriter, error) {
	if w := planningkit.WriterFrom(ctx).PlanCore; w != nil {
		return w, nil
	}
	if defaultTestPlanningWriter.PlanCore != nil {
		return defaultTestPlanningWriter.PlanCore, nil
	}
	return nil, errMissingPlanningCoreWriter
}

func planningActorFromPrincipal(principal Principal) (planningkit.Actor, error) {
	if principal.MemberID == "" && principal.InstallationID == "" && principal.AppID == "" && principal.TenantID != "" {
		return planningkit.Actor{SystemTenantID: principal.TenantID, RequestID: principal.RequestID}, nil
	}
	subject, err := principal.AuthorizationSubject()
	if err != nil {
		return planningkit.Actor{}, err
	}
	actor := planningkit.Actor{Subject: subject, RequestID: principal.RequestID}
	if principal.IsApplication() {
		if bearer, err := principal.InstallationBearer(); err == nil {
			actor.Bearer = bearer
		}
	}
	return actor, nil
}

func planAccessContextFromRecordAccess(access recordAccess) (planningkit.PlanAccessContext, error) {
	actor, err := planningActorFromPrincipal(access.actor)
	if err != nil {
		return planningkit.PlanAccessContext{}, err
	}
	return planningkit.PlanAccessContext{
		Actor:         actor,
		ProjectID:     access.projectID,
		Admin:         access.admin,
		ProjectEditor: access.projectEditor,
		Writing:       access.writing,
	}, nil
}

// Type aliases to planningkit DTOs shared with remaining Phase 2/3 paths.
type (
	CreateRecordPlanBaselineInput               = planningkit.CreateRecordPlanBaselineInput
	CrossProjectPlanEndpoint                    = planningkit.CrossProjectPlanEndpoint
	CrossProjectPlanDateRule                    = planningkit.CrossProjectPlanDateRule
	PendingDateRuleRevision                     = planningkit.PendingDateRuleRevision
	PlanActivityDependency                      = planningkit.PlanActivityDependency
	PlanActivityRevision                        = planningkit.PlanActivityRevision
	PlanSettingsRevision                        = planningkit.PlanSettingsRevision
	RecordPlanActivityDependencyResult          = planningkit.RecordPlanActivityDependencyResult
	RecordPlanBaselineSummary                   = planningkit.RecordPlanBaselineSummary
	RecordPlanCrossProjectDateRulePresetBinding = planningkit.RecordPlanCrossProjectDateRulePresetBinding
	RecordPlanDateRule                          = planningkit.RecordPlanDateRule
	RecordPlanMilestone                         = planningkit.RecordPlanMilestone
	RecordPlanPlannedDuration                   = planningkit.RecordPlanPlannedDuration
	RecordPlanGeneratedDeliverable              = planningkit.RecordPlanGeneratedDeliverable
	RecordPlanRowCriticalPath                   = planningkit.RecordPlanRowCriticalPath
	RecordTaskNodeBindingRevision               = planningkit.RecordTaskNodeBindingRevision
	TaskDependency                              = planningkit.TaskDependency
	UpdateCrossProjectPlanDateRuleInput         = planningkit.UpdateCrossProjectPlanDateRuleInput
	recordPlanPendingDateRuleProof              = planningkit.RecordPlanPendingDateRuleProof
	recordPlanAppliedDuration                   = planningkit.RecordPlanAppliedDuration
)

type RecordPlanNodeSchedule struct {
	NodeID   string   `json:"nodeId"`
	Schedule Schedule `json:"schedule"`
}

type nodeStartEvidence struct {
	collectCause bool
	internal     bool
}

const (
	currentRecordTaskNodeScope     = planningkit.CurrentRecordTaskNodeScopeSQL
	maxRecordPlanDescendants       = planningkit.MaxRecordPlanDescendants
	taskDependencyFinishToStart    = planningkit.TaskDependencyFinishToStart
	taskDependencyFinishToFinish   = planningkit.TaskDependencyFinishToFinish
	planActivityPredecessorFlowSQL = planningkit.PlanActivityPredecessorFlowSQL
	recordTaskNodeChangedEvent     = planningkit.RecordTaskNodeChangedEvent
)

// RecordPlanSettings preserves the internal unexported fields used by Phase 2/3
// draft/schedule code while converting cleanly to planningkit.RecordPlanSettings.
type RecordPlanSettings struct {
	Revision         int64                    `json:"-"`
	RevisionToken    PlanSettingsRevision     `json:"revision,omitempty"`
	NodeSchedules    []RecordPlanNodeSchedule `json:"nodeSchedules"`
	Milestones       []RecordPlanMilestone    `json:"milestones"`
	dateRules        *[]RecordPlanDateRule
	pendingDateRules *recordPlanPendingDateRuleProof
}

// RecordPlanRow preserves Phase 2/3 draft/schedule row fields while converting
// cleanly to/from planningkit.PlanRowCore.
type RecordPlanRow struct {
	ID                          string                           `json:"id"`
	ParentID                    string                           `json:"parentId,omitempty"`
	RecordID                    string                           `json:"recordId"`
	RecordRevision              int64                            `json:"-"`
	WorkItemRevision            WorkItemRevision                 `json:"recordRevision,omitempty"`
	ActivityRevision            PlanActivityRevision             `json:"activityRevision,omitempty"`
	NodeID                      string                           `json:"nodeId,omitempty"`
	MilestoneID                 string                           `json:"milestoneId,omitempty"`
	IsMilestone                 bool                             `json:"isMilestone,omitempty"`
	Kind                        string                           `json:"kind"`
	Title                       string                           `json:"title"`
	Status                      string                           `json:"status,omitempty"`
	StatusName                  string                           `json:"statusName,omitempty"`
	StatusCategory              string                           `json:"statusCategory,omitempty"`
	Schedule                    *Schedule                        `json:"schedule,omitempty"`
	BaseDurationWorkdays        *int                             `json:"baseDurationWorkdays,omitempty"`
	PlannedDurationWorkdays     *int                             `json:"plannedDurationWorkdays,omitempty"`
	PredecessorIDs              []string                         `json:"predecessorIds,omitempty"`
	TaskDependencies            []TaskDependency                 `json:"taskDependencies,omitempty"`
	CanEditTaskDependencies     bool                             `json:"canEditTaskDependencies,omitempty"`
	ActivityDependencies        []PlanActivityDependency         `json:"activityDependencies,omitempty"`
	CanEditActivityDependencies bool                             `json:"canEditActivityDependencies,omitempty"`
	CanEditDraftAssignees       bool                             `json:"canEditDraftAssignees,omitempty"`
	CanCoverTaskDates           bool                             `json:"canCoverTaskDates,omitempty"`
	CanEditMilestoneDue         bool                             `json:"canEditMilestoneDue,omitempty"`
	AssigneeIDs                 []string                         `json:"assigneeIds,omitempty"`
	PlanDeliverables            *RecordPlanDeliverableOptions    `json:"planDeliverables,omitempty"`
	GeneratedDeliverables       []RecordPlanGeneratedDeliverable `json:"generatedDeliverables,omitempty"`
	ActualStartAt               *time.Time                       `json:"actualStartAt,omitempty"`
	ActualEndAt                 *time.Time                       `json:"actualEndAt,omitempty"`
	CriticalPath                *RecordPlanRowCriticalPath       `json:"criticalPath,omitempty"`
	BaselineSchedule            *Schedule                        `json:"baselineSchedule,omitempty"`
	ElementsTotal               *int                             `json:"elementsTotal,omitempty"`
	ElementsSatisfied           *int                             `json:"elementsSatisfied,omitempty"`
	nodeScheduleVisible         bool
	ElementsBlocking            *int `json:"elementsBlocking,omitempty"`
}

type RecordPlanDeliverableOptions struct {
	Fields    []RecordPlanDeliverableField    `json:"fields,omitempty"`
	Relations []RecordPlanDeliverableRelation `json:"relations,omitempty"`
}

type RecordPlanDeliverableField struct {
	Field
	Value   json.RawMessage `json:"value,omitempty"`
	CanEdit bool            `json:"canEdit"`
}

type RecordPlanDeliverableRelation struct {
	ProjectPlanDeliverableRelation
	Name         string                             `json:"name"`
	TargetTypeID string                             `json:"targetTypeId"`
	Targets      []crossspacekit.RecordLinkEndpoint `json:"targets"`
	CanEdit      bool                               `json:"canEdit"`
}

type planActivityEndpoint struct {
	recordID string
	nodeID   string
}

func (endpoint planActivityEndpoint) id() string {
	return planningkit.PlanActivityEndpoint{RecordID: endpoint.recordID, NodeID: endpoint.nodeID}.ID()
}

func parsePlanActivityEndpoint(id string) (planActivityEndpoint, bool) {
	parsed, ok := planningkit.ParseActivityEndpoint(id)
	return planActivityEndpoint{recordID: parsed.RecordID, nodeID: parsed.NodeID}, ok
}

func toPlanningKitSettings(settings RecordPlanSettings) planningkit.RecordPlanSettings {
	var pending *planningkit.RecordPlanPendingDateRuleProof
	if settings.pendingDateRules != nil {
		copied := planningkit.RecordPlanPendingDateRuleProof(*settings.pendingDateRules)
		pending = &copied
	}
	var nodeSchedules []planningkit.RecordPlanNodeSchedule
	if settings.NodeSchedules != nil {
		nodeSchedules = make([]planningkit.RecordPlanNodeSchedule, len(settings.NodeSchedules))
		for i, ns := range settings.NodeSchedules {
			nodeSchedules[i] = planningkit.RecordPlanNodeSchedule{
				NodeID:   ns.NodeID,
				Schedule: *toPlanningKitSchedule(&ns.Schedule),
			}
		}
	}
	return planningkit.RecordPlanSettings{
		Revision:         settings.Revision,
		RevisionToken:    settings.RevisionToken,
		NodeSchedules:    nodeSchedules,
		Milestones:       settings.Milestones,
		DateRules:        settings.dateRules,
		PendingDateRules: pending,
	}
}

func fromPlanningKitSettings(settings planningkit.RecordPlanSettings) RecordPlanSettings {
	var pending *recordPlanPendingDateRuleProof
	if settings.PendingDateRules != nil {
		copied := recordPlanPendingDateRuleProof(*settings.PendingDateRules)
		pending = &copied
	}
	var nodeSchedules []RecordPlanNodeSchedule
	if settings.NodeSchedules != nil {
		nodeSchedules = make([]RecordPlanNodeSchedule, len(settings.NodeSchedules))
		for i, ns := range settings.NodeSchedules {
			nodeSchedules[i] = RecordPlanNodeSchedule{
				NodeID:   ns.NodeID,
				Schedule: *fromPlanningKitSchedule(&ns.Schedule),
			}
		}
	}
	return RecordPlanSettings{
		Revision:         settings.Revision,
		RevisionToken:    settings.RevisionToken,
		NodeSchedules:    nodeSchedules,
		Milestones:       settings.Milestones,
		dateRules:        settings.DateRules,
		pendingDateRules: pending,
	}
}

func toPlanningKitRowCore(row RecordPlanRow) planningkit.PlanRowCore {
	return planningkit.PlanRowCore{
		ID:                          row.ID,
		ParentID:                    row.ParentID,
		RecordID:                    row.RecordID,
		RecordRevision:              row.RecordRevision,
		WorkItemRevision:            planningkit.WorkItemRevision(row.WorkItemRevision),
		ActivityRevision:            row.ActivityRevision,
		NodeID:                      row.NodeID,
		MilestoneID:                 row.MilestoneID,
		IsMilestone:                 row.IsMilestone,
		Kind:                        row.Kind,
		Title:                       row.Title,
		Status:                      row.Status,
		StatusName:                  row.StatusName,
		StatusCategory:              row.StatusCategory,
		Schedule:                    toPlanningKitSchedule(row.Schedule),
		BaseDurationWorkdays:        row.BaseDurationWorkdays,
		PlannedDurationWorkdays:     row.PlannedDurationWorkdays,
		PredecessorIDs:              row.PredecessorIDs,
		TaskDependencies:            row.TaskDependencies,
		CanEditTaskDependencies:     row.CanEditTaskDependencies,
		ActivityDependencies:        row.ActivityDependencies,
		CanEditActivityDependencies: row.CanEditActivityDependencies,
		CanEditDraftAssignees:       row.CanEditDraftAssignees,
		CanCoverTaskDates:           row.CanCoverTaskDates,
		CanEditMilestoneDue:         row.CanEditMilestoneDue,
		AssigneeIDs:                 row.AssigneeIDs,
		GeneratedDeliverables:       row.GeneratedDeliverables,
		ActualStartAt:               row.ActualStartAt,
		ActualEndAt:                 row.ActualEndAt,
		CriticalPath:                row.CriticalPath,
		BaselineSchedule:            toPlanningKitSchedule(row.BaselineSchedule),
		ElementsTotal:               row.ElementsTotal,
		ElementsSatisfied:           row.ElementsSatisfied,
		ElementsBlocking:            row.ElementsBlocking,
		NodeScheduleVisible:         row.nodeScheduleVisible,
	}
}

func fromPlanningKitRowCore(row planningkit.PlanRowCore) RecordPlanRow {
	return RecordPlanRow{
		ID:                          row.ID,
		ParentID:                    row.ParentID,
		RecordID:                    row.RecordID,
		RecordRevision:              row.RecordRevision,
		WorkItemRevision:            WorkItemRevision(row.WorkItemRevision),
		ActivityRevision:            row.ActivityRevision,
		NodeID:                      row.NodeID,
		MilestoneID:                 row.MilestoneID,
		IsMilestone:                 row.IsMilestone,
		Kind:                        row.Kind,
		Title:                       row.Title,
		Status:                      row.Status,
		StatusName:                  row.StatusName,
		StatusCategory:              row.StatusCategory,
		Schedule:                    fromPlanningKitSchedule(row.Schedule),
		BaseDurationWorkdays:        row.BaseDurationWorkdays,
		PlannedDurationWorkdays:     row.PlannedDurationWorkdays,
		PredecessorIDs:              row.PredecessorIDs,
		TaskDependencies:            row.TaskDependencies,
		CanEditTaskDependencies:     row.CanEditTaskDependencies,
		ActivityDependencies:        row.ActivityDependencies,
		CanEditActivityDependencies: row.CanEditActivityDependencies,
		CanEditDraftAssignees:       row.CanEditDraftAssignees,
		CanCoverTaskDates:           row.CanCoverTaskDates,
		CanEditMilestoneDue:         row.CanEditMilestoneDue,
		AssigneeIDs:                 row.AssigneeIDs,
		GeneratedDeliverables:       row.GeneratedDeliverables,
		ActualStartAt:               row.ActualStartAt,
		ActualEndAt:                 row.ActualEndAt,
		CriticalPath:                row.CriticalPath,
		BaselineSchedule:            fromPlanningKitSchedule(row.BaselineSchedule),
		ElementsTotal:               row.ElementsTotal,
		ElementsSatisfied:           row.ElementsSatisfied,
		ElementsBlocking:            row.ElementsBlocking,
		nodeScheduleVisible:         row.NodeScheduleVisible,
	}
}

func toPlanningKitRows(rows []RecordPlanRow) []planningkit.PlanRowCore {
	result := make([]planningkit.PlanRowCore, len(rows))
	for i, row := range rows {
		result[i] = toPlanningKitRowCore(row)
	}
	return result
}

func fromPlanningKitRows(rows []planningkit.PlanRowCore) []RecordPlanRow {
	result := make([]RecordPlanRow, len(rows))
	for i, row := range rows {
		result[i] = fromPlanningKitRowCore(row)
	}
	return result
}

func syncRowsFromPlanningKit(dst []RecordPlanRow, src []planningkit.PlanRowCore) {
	for i := range dst {
		dst[i] = fromPlanningKitRowCore(src[i])
	}
}

func toPlanningKitApplyTaskTemplateInput(input ApplyTaskTemplateInput) planningkit.CreateTaskTemplateApplyInput {
	assignments := make(map[string]planningkit.TaskTemplateItemAssignments, len(input.ItemAssignments))
	for id, item := range input.ItemAssignments {
		assignments[id] = planningkit.TaskTemplateItemAssignments{
			AssigneeIDs:     item.AssigneeIDs,
			RoleAssignments: item.RoleAssignments,
		}
	}
	if len(assignments) == 0 {
		assignments = nil
	}
	return planningkit.CreateTaskTemplateApplyInput{
		AnchorDate:                            input.AnchorDate,
		ScheduleDirection:                     input.ScheduleDirection,
		ExpectedCalendarRevision:              input.ExpectedCalendarRevision,
		AssigneeIDs:                           input.AssigneeIDs,
		ExpectedConfigRevision:                input.ExpectedConfigRevision,
		ExpectedRoleDefaultsRevision:          input.ExpectedRoleDefaultsRevision,
		ExpectedBusinessLineDirectoryRevision: input.ExpectedBusinessLineDirectoryRevision,
		ItemAssignments:                       assignments,
		ItemValues:                            input.ItemValues,
	}
}

// Pure helpers delegated to planningkit and definitionkit/configmodel.
func equalRecordPlanDuration(a, b *int) bool { return planningkit.EqualRecordPlanDuration(a, b) }
func recordPlanRowID(recordID string) string { return planningkit.RecordPlanRowID(recordID) }
func scheduleLinkEnabled(value *bool) bool   { return planningkit.ScheduleLinkEnabled(value) }
func validRecordPlanRuleDate(date string) bool {
	return planningkit.ValidRecordPlanRuleDate(date)
}
func recordNodeTaskNotFound() error { return planningkit.RecordNodeTaskNotFound() }
func invalidRecordPlanMilestoneDateRule() error {
	return planningkit.InvalidRecordPlanMilestoneDateRule()
}
func taskTemplateNotFound() error { return planningkit.TaskTemplateNotFound() }
func visibleRecordNodeTasksSQL() string {
	return parameterizedVisibleRecordNodeTasksSQL("$1", "$2", "$3", "$4", "$5", "$6")
}
func parameterizedVisibleRecordNodeTasksSQL(tenant, project, record, node, member, admin string) string {
	return `FROM records r JOIN record_node_task_bindings binding ON ` + currentRecordTaskNodeScope + `
	JOIN records task ON (task.tenant_id,task.project_id,task.id)=
		(binding.tenant_id,binding.project_id,binding.task_id)
	WHERE (r.tenant_id,r.project_id,r.id,binding.owner_node_id)=(` + tenant + `,` + project + `,` + record + `,` + node + `)
	AND task.archived_at IS NULL AND ` + authzsql.RowVisible(authzsql.Table("task"), authzsql.Ref(member), authzsql.Ref(admin), authzsql.NotDeleted)
}
func planActivityAutomationOriginSQL(nodeID, collect string) string {
	return planningkit.PlanActivityAutomationOriginSQL(nodeID, collect)
}
func planActivityDoneSQL(nodeID string) string { return planningkit.PlanActivityDoneSQL(nodeID) }

func normalizeRecordPlanSettings(input RecordPlanSettings) (RecordPlanSettings, error) {
	normalized, err := planningkit.NormalizeRecordPlanSettings(toPlanningKitSettings(input))
	if err != nil {
		return RecordPlanSettings{}, err
	}
	return fromPlanningKitSettings(normalized), nil
}

func normalizeTaskTemplateItemAssignments(input map[string]TaskTemplateItemAssignments) (map[string]TaskTemplateItemAssignments, error) {
	if len(input) == 0 {
		return nil, nil
	}
	converted := make(map[string]planningkit.TaskTemplateItemAssignments, len(input))
	for id, entry := range input {
		converted[id] = planningkit.TaskTemplateItemAssignments{
			AssigneeIDs:     entry.AssigneeIDs,
			RoleAssignments: entry.RoleAssignments,
		}
	}
	normalized, err := planningkit.NormalizeTaskTemplateItemAssignments(converted)
	if err != nil {
		return nil, err
	}
	if len(normalized) == 0 {
		return nil, nil
	}
	result := make(map[string]TaskTemplateItemAssignments, len(normalized))
	for id, entry := range normalized {
		result[id] = TaskTemplateItemAssignments{
			AssigneeIDs:     entry.AssigneeIDs,
			RoleAssignments: entry.RoleAssignments,
		}
	}
	return result, nil
}

func findTaskTemplateWorkday(ctx context.Context, calendar workCalendarEvaluator, date time.Time, step, count int) (time.Time, error) {
	return planningkit.FindTaskTemplateWorkday(calendar.isWorking, ctx.Err, date, step, count)
}

func orderRecordPlanRows(rootID string, records, extras []RecordPlanRow) []RecordPlanRow {
	rootKey := recordPlanRowID(rootID)
	children := make(map[string][]RecordPlanRow)
	var root RecordPlanRow
	for _, record := range records {
		if record.ID == rootKey {
			root = record
		} else {
			children[record.ParentID] = append(children[record.ParentID], record)
		}
	}
	rows := make([]RecordPlanRow, 0, min(len(records), maxRecordPlanDescendants+1)+len(extras))
	rows = append(rows, root)
	rows = append(rows, extras...)
	remaining := maxRecordPlanDescendants
	var appendChildren func(string)
	appendChildren = func(parent string) {
		siblings := children[parent]
		slices.SortFunc(siblings, func(a, b RecordPlanRow) int {
			if title := strings.Compare(a.Title, b.Title); title != 0 {
				return title
			}
			return strings.Compare(a.ID, b.ID)
		})
		for _, row := range siblings {
			if remaining == 0 {
				return
			}
			remaining--
			rows = append(rows, row)
			appendChildren(row.ID)
		}
	}
	appendChildren(rootKey)
	visible := indexBy(rows, func(row RecordPlanRow) string { return row.ID })
	for i := range rows {
		rows[i].PredecessorIDs = slices.DeleteFunc(rows[i].PredecessorIDs, func(id string) bool {
			_, exists := visible[id]
			return !exists
		})
		rows[i].TaskDependencies = slices.DeleteFunc(rows[i].TaskDependencies, func(edge TaskDependency) bool {
			_, exists := visible[recordPlanRowID(edge.PredecessorID)]
			return !exists
		})
	}
	return rows
}

func projectRecordPlanDateRules(rows []RecordPlanRow, rules []RecordPlanDateRule) []RecordPlanDateRule {
	if len(rules) == 0 {
		return nil
	}
	byID := indexBy(rows, func(row RecordPlanRow) string { return row.ID })
	var visible []RecordPlanDateRule
	for _, rule := range rules {
		if byID[rule.SourceRowID].ID != "" && byID[rule.TargetRowID].ID != "" {
			visible = append(visible, rule)
		}
	}
	return visible
}

func appendRecordPlanRuleEdges(edges []recordPlanScheduleEdge, rows []RecordPlanRow, rules []RecordPlanDateRule) ([]recordPlanScheduleEdge, error) {
	if len(projectRecordPlanDateRules(rows, rules)) != len(rules) {
		return nil, incompleteRecordPlanScheduleScope()
	}
	byID := indexBy(rows, func(row RecordPlanRow) string { return row.ID })
	for _, rule := range rules {
		if (byID[rule.SourceRowID].IsMilestone && rule.SourceDate == "start") || (byID[rule.TargetRowID].IsMilestone && rule.TargetDate == "start") {
			return nil, invalidRecordPlanMilestoneDateRule()
		}
		ruleCopy := rule
		edges = append(edges, recordPlanScheduleEdge{From: rule.SourceRowID, To: rule.TargetRowID, Rule: &ruleCopy})
	}
	return edges, nil
}

func recordPlanDateRuleCycle(edges []recordPlanScheduleEdge) bool {
	pairs := make([][2]string, len(edges))
	for i, edge := range edges {
		pairs[i] = [2]string{edge.From, edge.To}
	}
	return planningkit.RecordPlanDateRuleCycle(pairs)
}

// Pure authoring validation helpers delegated to definitionkit/configmodel.
func invalidTaskTemplateOwnerNode() error { return configmodel.InvalidTaskTemplateOwnerNode() }
func hasDisabledTaskTemplateTarget(template TaskTemplate, disabled map[string]bool) bool {
	return configmodel.HasDisabledTaskTemplateTarget(template, disabled)
}
func firstInvalidTaskTemplateInitialLink(template TaskTemplate, items map[string]TaskTemplateItem, relations map[string]Relation) (TaskTemplateItem, error) {
	return configmodel.FirstInvalidTaskTemplateInitialLink(template, items, relations)
}
func validateTaskTemplateInitialLinks(template TaskTemplate, items map[string]TaskTemplateItem, relations map[string]Relation) error {
	return configmodel.ValidateTaskTemplateInitialLinks(template, items, relations)
}
func normalizeTaskTemplateScheduleRules(template *TaskTemplate) error {
	return configmodel.NormalizeTaskTemplateScheduleRules(template)
}
func validateTaskTemplateNodeDependencyShape(template TaskTemplate) error {
	return configmodel.ValidateTaskTemplateNodeDependencyShape(template)
}
func validateTaskTemplateNodeDependencies(template TaskTemplate, parent ProjectWorkItemType, workflows map[string]ProjectWorkflow) (TaskTemplateItem, error) {
	return configmodel.ValidateTaskTemplateNodeDependencies(template, parent, workflows)
}
func validateTaskTemplateOwnerNodes(template TaskTemplate, parent ProjectWorkItemType, workflows map[string]ProjectWorkflow) (TaskTemplateItem, error) {
	return configmodel.ValidateTaskTemplateOwnerNodes(template, parent, workflows)
}
func validateTaskTemplateScheduleOptions(date, direction string, revision *int64) error {
	return planningkit.ValidateTaskTemplateScheduleOptions(date, direction, revision)
}

// Read-only authorization helper used by record_creation_cross_project_date_rules.go.
func authorizePlanRecordRead(ctx context.Context, tx *sql.Tx, actor Principal, projectID, permissionID string) (recordAccess, recordFormAccess, error) {
	scope, err := recordAuthorizationContext(tx, actor, projectID, permissionID)
	if err != nil {
		return recordAccess{}, recordFormAccess{}, err
	}
	form, err := authorizeRecordFormAccess(ctx, scope.Transaction(), actor, scope.ProjectID(), scope.Permission().InstallationScope, false)
	if err != nil {
		return recordAccess{}, recordFormAccess{}, err
	}
	access := newRecordAccess(scope.Transaction(), actor, scope.ProjectID())
	access.admin, access.projectEditor = form.role == "admin", form.role == "editor"
	return access, form, nil
}

// Read-only config helper used by definition/config simulation and record creation.
func loadTaskTemplates(ctx context.Context, tx *sql.Tx, tenantID, projectID string, revision int64) ([]TaskTemplate, error) {
	items := []TaskTemplate{}
	if revision == 0 {
		return items, nil
	}
	var raw []byte
	var err error
	if writer, wErr := planCoreWriterFrom(ctx); wErr == nil {
		raw, err = writer.LoadTaskTemplatesRawTx(ctx, tx, tenantID, projectID, revision)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT COALESCE(NULLIF(snapshot->'taskTemplates', 'null'::jsonb), '[]'::jsonb)
			FROM project_config_revisions WHERE tenant_id = $1 AND project_id = $2 AND revision = $3`,
			tenantID, projectID, revision).Scan(&raw)
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &items); err != nil {
		return nil, err
	}
	return items, nil
}

func filterVisibleTaskTemplates(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, items []TaskTemplate) ([]TaskTemplate, error) {
	if len(items) == 0 {
		return items, nil
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return nil, err
	}
	if access.admin {
		return items, nil
	}
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return nil, err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return nil, err
	}
	visible, err := writer.VisibleTaskTemplateTypeIDsTx(ctx, tx, ctxAccess)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(items, func(template TaskTemplate) bool {
		return !visible[template.ParentTypeID] || slices.ContainsFunc(template.Items, func(item TaskTemplateItem) bool {
			return !visible[item.TypeID] || (actor.IsApplication() && item.AssigneeRoleID != "")
		})
	}), nil
}

// Transactional bridges delegating ALL planning-table reads & writes to planningkit.PlanCoreWriter.

func insertRecordPlanRevision(ctx context.Context, tx *sql.Tx, tenantID, projectID string, record Record, settings RecordPlanSettings) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	return writer.InsertRecordPlanRevisionTx(ctx, tx, tenantID, projectID, record.ID, toPlanningKitSettings(settings))
}

func saveRecordPlanPlannedDuration(ctx context.Context, access recordAccess, row RecordPlanRow, days *int) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	return writer.SaveRecordPlanPlannedDurationTx(ctx, access.tx, access.actor.TenantID, access.projectID, row.RecordID, row.NodeID, days)
}

func saveRecordTaskNodeBinding(ctx context.Context, access recordAccess, recordID string, task Record, nodeID string) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	dueDate := ""
	if task.Schedule != nil {
		dueDate = task.Schedule.DueDate
	}
	return writer.SaveRecordTaskNodeBindingTx(ctx, access.tx, access.actor.TenantID, access.projectID, recordID, task.ID, dueDate, nodeID)
}

func appendRecordTaskNodeChanged(ctx context.Context, tx *sql.Tx, actor Principal, projectID, recordID string, task Record, before, after string) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	pActor, err := planningActorFromPrincipal(actor)
	if err != nil {
		return err
	}
	return writer.AppendRecordTaskNodeChangedTx(ctx, tx, pActor, projectID, recordID, task.ID, task.Revision, before, after)
}

func loadRecordPlanSettings(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (RecordPlanSettings, error) {
	return loadRecordPlanSettingsProjection(ctx, tx, tenantID, projectID, recordID, false)
}

func loadRecordPlanSettingsProjection(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string, includePendingDateRules bool) (RecordPlanSettings, error) {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return RecordPlanSettings{}, err
	}
	settings, err := writer.LoadRecordPlanSettingsTx(ctx, tx, tenantID, projectID, recordID, includePendingDateRules)
	if err != nil {
		return RecordPlanSettings{}, err
	}
	return fromPlanningKitSettings(settings), nil
}

func loadTaskDependencies(ctx context.Context, tx *sql.Tx, tenantID, projectID, taskID string) ([]TaskDependency, error) {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return nil, err
	}
	return writer.LoadTaskDependenciesTx(ctx, tx, tenantID, projectID, taskID)
}

func validateRecordTaskOwnerNode(ctx context.Context, access recordAccess, parent Record, nodeID string, requireUpdate bool) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return err
	}
	return writer.ValidateRecordTaskOwnerNodeTx(ctx, access.tx, ctxAccess, parent.ID, parent.RoleAssignments, nodeID, requireUpdate)
}

func checkTaskTemplateReplayNodeAccess(ctx context.Context, access recordAccess, parentID, templateID string, requireUpdate bool) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return err
	}
	return writer.CheckTaskTemplateReplayNodeAccessTx(ctx, access.tx, ctxAccess, parentID, templateID, requireUpdate)
}

func selectRecordPlanRows(ctx context.Context, access recordAccess, rootID string) ([]RecordPlanRow, bool, error) {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return nil, false, err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return nil, false, err
	}
	rows, truncated, err := writer.SelectRecordPlanRowsTx(ctx, access.tx, ctxAccess, rootID)
	if err != nil {
		return nil, false, err
	}
	return fromPlanningKitRows(rows), truncated, nil
}

func projectRecordPlanActivities(ctx context.Context, access recordAccess, root Record, settings RecordPlanSettings) ([]RecordPlanRow, *recordFlowSnapshot, error) {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return nil, nil, err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return nil, nil, err
	}
	flow, err := recordNodeFlow(ctx, access.tx, access.actor.TenantID, access.projectID, root.ID)
	if err != nil {
		return nil, nil, err
	}
	rows, err := writer.ProjectRecordPlanActivitiesTx(ctx, access.tx, ctxAccess, root.ID, root.Revision, root.RoleAssignments, toPlanningKitSettings(settings))
	if err != nil {
		return nil, nil, err
	}
	return fromPlanningKitRows(rows), flow, nil
}

func projectRecordPlanNodeDateAccess(ctx context.Context, access recordAccess, root Record, _ recordFlowSnapshot, rows []RecordPlanRow) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return err
	}
	converted := toPlanningKitRows(rows)
	if err := writer.ProjectRecordPlanNodeDateAccessTx(ctx, access.tx, ctxAccess, root.ID, root.Status, root.RoleAssignments, converted); err != nil {
		return err
	}
	syncRowsFromPlanningKit(rows, converted)
	return nil
}

func projectRecordPlanPlannedDurations(ctx context.Context, access recordAccess, rows []RecordPlanRow) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	converted := toPlanningKitRows(rows)
	if err := writer.ProjectRecordPlanPlannedDurationsTx(ctx, access.tx, access.actor.TenantID, access.projectID, converted); err != nil {
		return err
	}
	syncRowsFromPlanningKit(rows, converted)
	return nil
}

func projectRecordPlanTaskEditAccess(ctx context.Context, access recordAccess, rows []RecordPlanRow, lockGroups bool) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return err
	}
	converted := toPlanningKitRows(rows)
	if err := writer.ProjectRecordPlanTaskEditAccessTx(ctx, access.tx, ctxAccess, converted, lockGroups); err != nil {
		return err
	}
	syncRowsFromPlanningKit(rows, converted)
	return nil
}

func loadEffectiveRecordPlanDateRules(ctx context.Context, access recordAccess, rootID string, flow *recordFlowSnapshot, override *[]RecordPlanDateRule) ([]RecordPlanDateRule, error) {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return nil, err
	}
	var flowRules []RecordPlanDateRule
	if flow != nil && flow.NodeFlow != nil {
		prefix := "node:" + rootID + ":"
		for _, rule := range flow.NodeFlow.ScheduleRules {
			flowRules = append(flowRules, RecordPlanDateRule{
				SourceRowID:    prefix + rule.SourceNodeID,
				SourceDate:     rule.SourceDate,
				TargetRowID:    prefix + rule.TargetNodeID,
				TargetDate:     rule.TargetDate,
				OffsetWorkdays: rule.OffsetWorkdays,
			})
		}
	}
	return writer.LoadEffectiveRecordPlanDateRulesTx(ctx, access.tx, access.actor.TenantID, access.projectID, rootID, flowRules, override)
}

func (access recordAccess) requirePlanTaskAncestorsVisible(ctx context.Context, ids []string) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return err
	}
	return writer.RequirePlanTaskAncestorsVisibleTx(ctx, access.tx, ctxAccess, ids)
}

func bumpPlanDependencyRevision(ctx context.Context, tx *sql.Tx, tenantID, projectID string, target *Record) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	rev, err := writer.BumpPlanDependencyRevisionTx(ctx, tx, tenantID, projectID, target.ID, target.Revision)
	if err != nil {
		return err
	}
	target.Revision = rev
	return nil
}

func checkRecordTransitionPredecessors(ctx context.Context, tx *sql.Tx, tenantID, projectID string, current Record, nextStatus string, collectCause bool) (automationCause, error) {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return automationCause{}, err
	}
	before, after := statusCategory(current.Workflow, current.Status), statusCategory(current.Workflow, nextStatus)
	cause, err := writer.CheckRecordTransitionPredecessorsTx(ctx, tx, tenantID, projectID, current.ID, current.PredecessorIDs, before, after, collectCause)
	return automationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}, err
}

func checkTaskPredecessors(ctx context.Context, tx *sql.Tx, tenantID, projectID string, current Record, checkStart, checkFinish, collectCause bool) (automationCause, error) {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return automationCause{}, err
	}
	cause, err := writer.CheckTaskPredecessorsTx(ctx, tx, tenantID, projectID, current.ID, current.PredecessorIDs, checkStart, checkFinish, collectCause)
	return automationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}, err
}

func checkPlanActivityPredecessors(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, checkStart, checkFinish, collectCause bool) (automationCause, error) {
	return checkPlanActivityPredecessorsWithLocalNodes(ctx, tx, tenantID, projectID, recordID, nodeID, checkStart, checkFinish, collectCause, nil)
}

func checkPlanActivityPredecessorsWithLocalNodes(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, nodeID string, checkStart, checkFinish, collectCause bool, completedLocalNodes []string) (automationCause, error) {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return automationCause{}, err
	}
	cause, err := writer.CheckPlanActivityPredecessorsTx(ctx, tx, tenantID, projectID, recordID, nodeID, checkStart, checkFinish, collectCause, completedLocalNodes)
	return automationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}, err
}

func recordHasPlanNodeDependencies(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (bool, error) {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return false, err
	}
	return writer.RecordHasPlanNodeDependenciesTx(ctx, tx, tenantID, projectID, recordID)
}

func wakePlanNodeStartsForCompletedTask(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, before, after Record, evidence nodeStartEvidence) error {
	if statusCategory(before.Workflow, before.Status) == "done" || statusCategory(after.Workflow, after.Status) != "done" {
		return nil
	}
	_, err := wakePlanNodeStartsWithEvidence(ctx, tx, actor, projectID, []string{after.ID}, evidence)
	return err
}

func wakePlanNodeStarts(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, completedTaskIDs []string) ([]string, error) {
	return wakePlanNodeStartsWithEvidence(ctx, tx, actor, projectID, completedTaskIDs, nodeStartEvidence{})
}

func wakePlanNodeStartsWithEvidence(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, completedTaskIDs []string, evidence nodeStartEvidence) ([]string, error) {
	if len(completedTaskIDs) == 0 {
		return nil, nil
	}
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return nil, err
	}
	owners, err := writer.ListCompletedTaskPlanNodeWakeOwnersTx(ctx, tx, actor.TenantID, projectID, completedTaskIDs)
	if err != nil {
		return nil, err
	}
	for _, ownerID := range owners {
		if evidence.internal {
			command := nodeStartReconciliation{tx: tx, tenantID: actor.TenantID, projectID: projectID, recordID: ownerID, cause: automationCauseFrom(ctx, tx, actor.TenantID)}
			if err := command.reconcile(ctx); err != nil {
				return nil, err
			}
			continue
		}
		if err := reconcileRecordNodeStartAttemptsWithCauses(ctx, tx, actor, projectID, ownerID, false, evidence.collectCause, nil); err != nil {
			return nil, err
		}
	}
	return owners, nil
}

// --- Phase 2 transitional forwarders to domain/planning (removed in Phase 3) ---

const maxGeneratedPlanDeliverables = planningkit.MaxGeneratedPlanDeliverables

type recordCreation struct {
	Record
	isTask            bool
	configRevision    int64
	flow              *recordFlowSnapshot
	taskDeliverables  *ProjectPlanDeliverables
	deliverableBudget *int
}

func normalizeProjectPlanDraftPermissions(flow *ProjectNodeFlow) error {
	return configmodel.NormalizeProjectPlanDraftPermissions(flow)
}

func validateProjectPlanDraftRoles(policy *ProjectPlanDraftPermissions, boundRoles map[string]bool) error {
	return configmodel.ValidateProjectPlanDraftRoles(policy, boundRoles)
}

func validateDefinedProjectPlanDraftRoles(policy *ProjectPlanDraftPermissions, roles map[string]ProjectRoleDefinition) error {
	return configmodel.ValidateDefinedProjectPlanDraftRoles(policy, roles)
}

func planDeliverableIncomplete() error {
	return planningkit.PlanDeliverableIncomplete()
}

func planDeliverableConclusionUnmet() error {
	return planningkit.PlanDeliverableConclusionUnmet()
}

func missingCrossProjectPlanDateRule() error {
	return planningkit.MissingCrossProjectPlanDateRule()
}

func encodeRecordJSON(record Record) ([]byte, error) {
	wi := workItemRecordFrom(record)
	return json.Marshal(struct {
		Record          any      `json:"record"`
		InactiveRoleIDs []string `json:"inactiveRoleIds,omitempty"`
	}{Record: wi, InactiveRoleIDs: record.inactiveRoleIDs})
}

func encodeNodeFlowJSON(flow *recordFlowSnapshot) ([]byte, error) {
	if flow == nil || flow.NodeFlow == nil {
		return nil, nil
	}
	return json.Marshal(flow.NodeFlow)
}

func encodeDeliverableSourcePayload(source recordCreation) (planningkit.DeliverableSourcePayload, error) {
	recJSON, err := encodeRecordJSON(source.Record)
	if err != nil {
		return planningkit.DeliverableSourcePayload{}, err
	}
	flowJSON, err := encodeNodeFlowJSON(source.flow)
	if err != nil {
		return planningkit.DeliverableSourcePayload{}, err
	}
	var tdJSON []byte
	if source.taskDeliverables != nil {
		tdJSON, err = json.Marshal(source.taskDeliverables)
		if err != nil {
			return planningkit.DeliverableSourcePayload{}, err
		}
	}
	return planningkit.DeliverableSourcePayload{
		RecordJSON:           recJSON,
		IsTask:               source.isTask,
		ConfigRevision:       source.configRevision,
		NodeFlowJSON:         flowJSON,
		TaskDeliverablesJSON: tdJSON,
		DeliverableBudget:    source.deliverableBudget,
	}, nil
}

func recordPlanDraftPermissions(ctx context.Context, access recordAccess, root Record, flow *recordFlowSnapshot) (bool, bool, error) {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return false, false, err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return false, false, err
	}
	recJSON, err := encodeRecordJSON(root)
	if err != nil {
		return false, false, err
	}
	flowJSON, err := encodeNodeFlowJSON(flow)
	if err != nil {
		return false, false, err
	}
	return writer.RecordPlanDraftPermissionsTx(ctx, access.tx, ctxAccess, recJSON, flowJSON)
}

func requireRecordPlanLivePublication(ctx context.Context, access recordAccess, root Record, flow *recordFlowSnapshot) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return err
	}
	recJSON, err := encodeRecordJSON(root)
	if err != nil {
		return err
	}
	flowJSON, err := encodeNodeFlowJSON(flow)
	if err != nil {
		return err
	}
	return writer.RequireRecordPlanLivePublicationTx(ctx, access.tx, ctxAccess, recJSON, flowJSON)
}

func requireRecordSchedulePublication(ctx context.Context, access recordAccess, record Record) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return err
	}
	recJSON, err := encodeRecordJSON(record)
	if err != nil {
		return err
	}
	return writer.RequireRecordSchedulePublicationTx(ctx, access.tx, ctxAccess, recJSON)
}

func requireDeliverableFieldPublication(ctx context.Context, access recordAccess, revision int64, record Record, fields []string) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return err
	}
	recJSON, err := encodeRecordJSON(record)
	if err != nil {
		return err
	}
	return writer.RequireDeliverableFieldPublicationTx(ctx, access.tx, ctxAccess, revision, recJSON, fields)
}

func requireDeliverableLinkPublication(ctx context.Context, access recordAccess, revision int64, link Link) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return err
	}
	return writer.RequireDeliverableLinkPublicationTx(ctx, access.tx, ctxAccess, revision, link.RelationID, link.SourceID, link.TargetID)
}

func generateRecordPlanDeliverables(ctx context.Context, access recordAccess, source recordCreation) error {
	return generateRecordPlanDeliverablesAtEpoch(ctx, access, source, 0)
}

func generateRecordPlanDeliverablesAtEpoch(ctx context.Context, access recordAccess, source recordCreation, epoch int64) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return err
	}
	payload, err := encodeDeliverableSourcePayload(source)
	if err != nil {
		return err
	}
	return writer.GenerateRecordPlanDeliverablesAtEpochTx(ctx, access.tx, ctxAccess, payload, epoch)
}

func validateAutomationPlanDeliverables(ctx context.Context, access recordAccess, source recordCreation, remaining *int) error {
	return validatePlanDeliverableGeneration(ctx, access, source, remaining, true)
}

func validatePlanDeliverableGeneration(ctx context.Context, access recordAccess, source recordCreation, remaining *int, automation bool) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return err
	}
	payload, err := encodeDeliverableSourcePayload(source)
	if err != nil {
		return err
	}
	return writer.ValidatePlanDeliverableGenerationTx(ctx, access.tx, ctxAccess, payload, remaining, automation)
}

func prepareAddReviewElementDeliverable(ctx context.Context, access recordAccess, source Record, flowConfigRevision, workflowEpoch int64,
	node ProjectWorkflowNode, elementKey string,
) (func(context.Context) (string, error), error) {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return nil, err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return nil, err
	}
	recJSON, err := encodeRecordJSON(source)
	if err != nil {
		return nil, err
	}
	nodeJSON, err := json.Marshal(node)
	if err != nil {
		return nil, err
	}
	return writer.PrepareAddReviewElementDeliverableTx(ctx, access.tx, ctxAccess, recJSON, flowConfigRevision, workflowEpoch, nodeJSON, elementKey)
}

func (access recordAccess) recoverTrimmedRecordReviewElement(ctx context.Context, deliverableID string) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return err
	}
	return writer.RecoverTrimmedRecordReviewElementTx(ctx, access.tx, ctxAccess, deliverableID)
}

func trimReviewElementDeliverableBinding(ctx context.Context, tx *sql.Tx, tenantID, projectID, deliverableID string, attempt int) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	return writer.TrimReviewElementDeliverableBindingTx(ctx, tx, tenantID, projectID, deliverableID, attempt)
}

func requirePlanDeliverablesCompleted(ctx context.Context, tx *sql.Tx, tenantID, projectID string, source Record, nodeID string, plan *ProjectPlanDeliverables) error {
	_, err := checkPlanDeliverablesCompleted(ctx, tx, tenantID, projectID, source, nodeID, plan, nil, false)
	return err
}

func checkPlanDeliverablesCompleted(ctx context.Context, tx *sql.Tx, tenantID, projectID string, source Record,
	nodeID string, plan *ProjectPlanDeliverables, plannedCategories map[string]string, collectCause bool) (automationCause, error) {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return automationCause{}, err
	}
	var planJSON []byte
	if plan != nil {
		planJSON, err = json.Marshal(plan)
		if err != nil {
			return automationCause{}, err
		}
	}
	cause, err := writer.CheckPlanDeliverablesCompletedTx(ctx, tx, tenantID, projectID, source.ID, nodeID, planJSON, plannedCategories, collectCause)
	return automationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}, err
}

func requireTaskPlanDeliverablesCompletedWithStatuses(ctx context.Context, tx *sql.Tx, tenantID, projectID string, source Record, plannedCategories map[string]string) error {
	_, err := checkTaskPlanDeliverablesCompleted(ctx, tx, tenantID, projectID, source, plannedCategories, false)
	return err
}

func checkTaskPlanDeliverablesCompleted(ctx context.Context, tx *sql.Tx, tenantID, projectID string,
	source Record, plannedCategories map[string]string, collectCause bool) (automationCause, error) {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return automationCause{}, err
	}
	cause, err := writer.CheckTaskPlanDeliverablesCompletedTx(ctx, tx, tenantID, projectID, source.ID, source.TypeID, plannedCategories, collectCause)
	return automationCause{ProjectID: cause.ProjectID, RunID: cause.RunID}, err
}

func requireCrossProjectPlanEndpoint(ctx context.Context, access recordAccess, rootID string, endpoint planActivityEndpoint) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	ctxAccess, err := planAccessContextFromRecordAccess(access)
	if err != nil {
		return err
	}
	return writer.RequireCrossProjectPlanEndpointTx(ctx, access.tx, ctxAccess, rootID, planningkit.PlanActivityEndpoint{
		RecordID: endpoint.recordID, NodeID: endpoint.nodeID,
	})
}

func requireCrossProjectMilestoneRuleDate(ctx context.Context, tx *sql.Tx, tenantID, projectID string, endpoint planActivityEndpoint, date string) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	return writer.RequireCrossProjectMilestoneRuleDateTx(ctx, tx, tenantID, projectID, planningkit.PlanActivityEndpoint{
		RecordID: endpoint.recordID, NodeID: endpoint.nodeID,
	}, date)
}

func bindCrossProjectDateRulePresets(ctx context.Context, seed CrossProjectPlanReference, flow *ProjectNodeFlow,
	bindings []RecordPlanCrossProjectDateRulePresetBinding) ([]CrossProjectPlanDateRule, error) {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return nil, err
	}
	flowJSON, err := json.Marshal(flow)
	if err != nil {
		return nil, err
	}
	return writer.BindCrossProjectDateRulePresets(seed, flowJSON, bindings)
}

type crossProjectDateRulePresetChange struct {
	target CrossProjectPlanReference
	input  UpdateCrossProjectPlanDateRuleInput
}

func stageCrossProjectDateRulePresets(ctx context.Context, tx *sql.Tx, tenantID string, rules []CrossProjectPlanDateRule) ([]crossProjectDateRulePresetChange, error) {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return nil, err
	}
	staged, err := writer.StageCrossProjectDateRulePresetsTx(ctx, tx, tenantID, rules)
	if err != nil {
		return nil, err
	}
	changes := make([]crossProjectDateRulePresetChange, len(staged))
	for i, item := range staged {
		changes[i] = crossProjectDateRulePresetChange{target: item.Target, input: item.Input}
	}
	return changes, nil
}

func appendCrossProjectPlanDateRuleEvent(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, target Record, input UpdateCrossProjectPlanDateRuleInput, operation string, offset int) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	planningActor, err := planningActorFromPrincipal(actor)
	if err != nil {
		return err
	}
	return writer.AppendCrossProjectPlanDateRuleEventTx(ctx, tx, planningActor, projectID, target.ID, target.Revision, input, operation, offset)
}

func markRecordCreateDateRulesPending(ctx context.Context, access recordAccess, record Record) error {
	writer, err := planCoreWriterFrom(ctx)
	if err != nil {
		return err
	}
	return writer.MarkRecordCreateDateRulesPendingTx(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID)
}
