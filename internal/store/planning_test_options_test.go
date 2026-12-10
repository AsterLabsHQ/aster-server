package store

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/planningkit"
	"ones.local/backend/internal/testworld/planningfixture"
	"ones.local/backend/internal/testworld/workitemfixture"
)

// Test-only type aliases and constants for deleted Phase 1 planning shells in
// package store, allowing existing integration tests in package store_test to
// exercise internal/domain/planning through PlanningForTest(repo).
const (
	PlanDeliverableGateSatisfied       = planningkit.PlanDeliverableGateSatisfied
	PlanDeliverableGatePending         = planningkit.PlanDeliverableGatePending
	PlanDeliverableGateUnmet           = planningkit.PlanDeliverableGateUnmet
	PlanDeliverableGateTrimmed         = planningkit.PlanDeliverableGateTrimmed
	planDeliverableConclusionUnmetCode = planningkit.PlanDeliverableConclusionUnmetCode
)

type (
	CreateRecordPlanBaselineInput               = planningkit.CreateRecordPlanBaselineInput
	CrossProjectPlanDateRule                    = planningkit.CrossProjectPlanDateRule
	CrossProjectPlanReference                   = planningkit.CrossProjectPlanReference
	PendingDateRuleRevision                     = planningkit.PendingDateRuleRevision
	PlanActivityDependency                      = planningkit.PlanActivityDependency
	PlanActivityRevision                        = planningkit.PlanActivityRevision
	RecordPlanActivityDependencyResult          = planningkit.RecordPlanActivityDependencyResult
	RecordPlanBaselineSummary                   = planningkit.RecordPlanBaselineSummary
	RecordPlanCrossProjectDateRulePresetBinding = planningkit.RecordPlanCrossProjectDateRulePresetBinding
	RecordPlanGeneratedDeliverable              = planningkit.RecordPlanGeneratedDeliverable
	RecordPlanPlannedDuration                   = planningkit.RecordPlanPlannedDuration
	RecordPlanRowCriticalPath                   = planningkit.RecordPlanRowCriticalPath
	RecordTaskNodeBindingRevision               = planningkit.RecordTaskNodeBindingRevision
	TaskDependency                              = planningkit.TaskDependency
	UpdateCrossProjectPlanDateRuleInput         = planningkit.UpdateCrossProjectPlanDateRuleInput
	RecordPlanScheduleChange                    = planningfixture.RecordPlanScheduleChange
	RecordPlanScheduleDuration                  = planningfixture.RecordPlanScheduleDuration
	RecordPlanScheduleInput                     = planningfixture.RecordPlanScheduleInput
	RecordPlanScheduleItem                      = planningfixture.RecordPlanScheduleItem
	RecordPlanSchedulePreview                   = planningfixture.RecordPlanSchedulePreview
	RecordPlanScheduleApplyResult               = planningfixture.RecordPlanScheduleApplyResult
	ApplyRecordPlanScheduleInput                = planningfixture.ApplyRecordPlanScheduleInput
	RecordPlanScheduleScope                     = planningfixture.RecordPlanScheduleScope
	RecordPlanScheduleScopePlan                 = planningfixture.RecordPlanScheduleScopePlan
	RecordPlanScheduleScopeActivity             = planningfixture.RecordPlanScheduleScopeActivity
	CrossProjectPlanScheduleDuration            = planningfixture.CrossProjectPlanScheduleDuration
	CrossProjectPlanScheduleChange              = planningfixture.CrossProjectPlanScheduleChange
	CrossProjectPlanScheduleInput               = planningfixture.CrossProjectPlanScheduleInput
	CrossProjectPlanSchedulePreview             = planningfixture.CrossProjectPlanSchedulePreview
	CrossProjectPlanSchedulePlanPreview         = planningfixture.CrossProjectPlanSchedulePlanPreview
	CrossProjectPlanScheduleItem                = planningfixture.CrossProjectPlanScheduleItem
	ApplyCrossProjectPlanScheduleInput          = planningfixture.ApplyCrossProjectPlanScheduleInput
	CrossProjectPlanScheduleApplyResult         = planningfixture.CrossProjectPlanScheduleApplyResult
	CrossProjectPlanSchedulePlanResult          = planningfixture.CrossProjectPlanSchedulePlanResult
	RecordPlanRow                               = planningfixture.RecordPlanRow
	RecordPlanDeliverableOptions                = planningfixture.RecordPlanDeliverableOptions
	RecordPlanDeliverableField                  = planningfixture.RecordPlanDeliverableField
	RecordPlanDeliverableRelation               = planningfixture.RecordPlanDeliverableRelation

	RecordPlanSettingsView struct {
		RecordPlanSettings
		FullRevision *PlanSettingsRevision `json:"revision,omitempty"`
	}
	RecordPlan struct {
		RecordID                     string                              `json:"recordId"`
		RecordRevision               int64                               `json:"-"`
		WorkItemRevision             WorkItemRevision                    `json:"recordRevision"`
		CanEdit                      bool                                `json:"canEdit"`
		CanPublishDirect             *bool                               `json:"canPublishDirect,omitempty"`
		Settings                     RecordPlanSettingsView              `json:"settings"`
		Rows                         []RecordPlanRow                     `json:"rows"`
		Truncated                    bool                                `json:"truncated,omitempty"`
		DateRules                    []RecordPlanDateRule                `json:"dateRules,omitempty"`
		DateRulesOverridden          bool                                `json:"dateRulesOverridden,omitempty"`
		CrossProjectDateRulePresets  []ProjectCrossProjectDateRulePreset `json:"crossProjectDateRulePresets,omitempty"`
		PendingCrossProjectDateRules *RecordPlanPendingDateRules         `json:"pendingCrossProjectDateRules,omitempty"`
		CriticalPath                 *RecordPlanCriticalPath             `json:"criticalPath,omitempty"`
		Baseline                     *RecordPlanBaselineSummary          `json:"baseline,omitempty"`
		BaselinePartial              bool                                `json:"baselinePartial,omitempty"`
	}
	UpdateRecordPlanInput struct {
		RecordRevision   WorkItemRevision     `json:"recordRevision"`
		SettingsRevision PlanSettingsRevision `json:"revision"`
		RecordPlanSettings
	}
	UpdateRecordPlanDateRulesInput struct {
		RecordRevision WorkItemRevision      `json:"recordRevision"`
		Revision       PlanSettingsRevision  `json:"revision"`
		Rules          *[]RecordPlanDateRule `json:"rules"`
	}
	RecordPlanDeliverableConclusion           = planningkit.RecordPlanDeliverableConclusion
	RecordPlanOptions                         = planningkit.RecordPlanOptions
	RecordPlanCriticalEdge                    = planningkit.RecordPlanCriticalEdge
	RecordPlanCriticalPath                    = planningkit.RecordPlanCriticalPath
	RecordPlanActivityRevisionResult          = planningkit.RecordPlanActivityRevisionResult
	UpdateRecordPlanTaskDependenciesInput     = planningkit.UpdateRecordPlanTaskDependenciesInput
	RecordPlanTaskDependencyResult            = planningkit.RecordPlanTaskDependencyResult
	UpdateRecordPlanActivityDependenciesInput = planningkit.UpdateRecordPlanActivityDependenciesInput
	UpdateRecordPlanDateRulesResult           = planningkit.UpdateRecordPlanDateRulesResult
	RecordNodeTask                            = planningkit.RecordNodeTask
	RecordNodeTasks                           = planningkit.RecordNodeTasks
	SetRecordTaskNodeInput                    = planningkit.SetRecordTaskNodeInput
	RecordTaskNodeBinding                     = planningkit.RecordTaskNodeBinding
	TaskTemplateScheduleInput                 = planningkit.TaskTemplateScheduleInput
	TaskTemplateScheduleItem                  struct {
		ItemID      string   `json:"itemId"`
		Title       string   `json:"title"`
		OwnerNodeID string   `json:"ownerNodeId,omitempty"`
		Schedule    Schedule `json:"schedule"`
	}
	TaskTemplateSchedulePreview struct {
		ConfigRevision   int64                      `json:"configRevision"`
		CalendarRevision int64                      `json:"calendarRevision"`
		Items            []TaskTemplateScheduleItem `json:"items"`
	}
	RecordPlanBaselineList                          = planningkit.RecordPlanBaselineList
	RecordPlanBaselineRow                           = planningkit.RecordPlanBaselineRow
	RecordPlanBaseline                              = planningkit.RecordPlanBaseline
	UpdateRecordPlanBaselineInput                   = planningkit.UpdateRecordPlanBaselineInput
	BatchCreateRecordPlanBaselinesInput             = planningkit.BatchCreateRecordPlanBaselinesInput
	BatchCreateRecordPlanBaselineItem               = planningkit.BatchCreateRecordPlanBaselineItem
	BatchCreateRecordPlanBaselinesResult            = planningkit.BatchCreateRecordPlanBaselinesResult
	CompareRecordPlanBaselinesInput                 = planningkit.CompareRecordPlanBaselinesInput
	RecordPlanBaselineCompareRow                    = planningkit.RecordPlanBaselineCompareRow
	RecordPlanBaselineCompareSummary                = planningkit.RecordPlanBaselineCompareSummary
	RecordPlanBaselineCompareResult                 = planningkit.RecordPlanBaselineCompareResult
	RecordPlanPendingDateRules                      = planningkit.RecordPlanPendingDateRules
	RecordPlanDraftRevision                         = planningfixture.RecordPlanDraftRevision
	RecordPlanDraftDates                            = planningfixture.RecordPlanDraftDates
	RecordPlanDraftEstimate                         = planningfixture.RecordPlanDraftEstimate
	RecordPlanDraftDeliverableLink                  = planningfixture.RecordPlanDraftDeliverableLink
	RecordPlanDraftDeliverables                     = planningfixture.RecordPlanDraftDeliverables
	RecordPlanDraftEdit                             = planningfixture.RecordPlanDraftEdit
	RecordPlanDraft                                 = planningfixture.RecordPlanDraft
	SaveRecordPlanDraftInput                        = planningfixture.SaveRecordPlanDraftInput
	ResetRecordPlanDraftInput                       = planningfixture.ResetRecordPlanDraftInput
	PreviewRecordPlanDraftInput                     = planningfixture.PreviewRecordPlanDraftInput
	PublishRecordPlanDraftInput                     = planningfixture.PublishRecordPlanDraftInput
	RecordPlanDraftDifference                       = planningfixture.RecordPlanDraftDifference
	RecordPlanDraftPreview                          = planningfixture.RecordPlanDraftPreview
	RecordPlanDraftPublishResult                    = planningfixture.RecordPlanDraftPublishResult
	CrossProjectPlanDependency                      = planningfixture.CrossProjectPlanDependency
	CrossProjectPlanDependencyQuery                 = planningfixture.CrossProjectPlanDependencyQuery
	CrossProjectPlanDependencyPage                  = planningfixture.CrossProjectPlanDependencyPage
	UpdateCrossProjectPlanDependencyInput           = planningfixture.UpdateCrossProjectPlanDependencyInput
	CrossProjectPlanDateRuleQuery                   = planningfixture.CrossProjectPlanDateRuleQuery
	CrossProjectPlanDateRulePage                    = planningfixture.CrossProjectPlanDateRulePage
	ApplyRecordPlanCrossProjectDateRulePresetsInput struct {
		Revision WorkItemRevision                              `json:"revision"`
		Bindings []RecordPlanCrossProjectDateRulePresetBinding `json:"bindings"`
		Plans    []CrossProjectPlanReference                   `json:"plans"`
	}
	RecordPlanCrossProjectDateRulePresetsResult struct {
		RecordID         string           `json:"recordId"`
		Revision         int64            `json:"-"`
		WorkItemRevision WorkItemRevision `json:"revision"`
		ChangedCount     int              `json:"changedCount"`
	}
)

func newBarePlanningServiceForTest(repo *Store) *planningfixture.Service {
	var db *sql.DB
	if repo != nil {
		db = repo.db
	}
	var svc *planningfixture.Service
	svc = planningfixture.New(db, planningfixture.WorkTimeCollaborators{
		AuthorizeRecordRead:       AuthorizeWorkTimeRecordReadTx,
		AuthorizeSummaryRead:      AuthorizeWorkTimeSummaryReadTx,
		AuthorizeWrite:            AuthorizeWorkTimeWriteTx,
		LookupIdempotency:         LookupWorkTimeIdempotencyTx,
		SaveIdempotency:           SaveWorkTimeIdempotencyTx,
		AppendWorkTimeEntryOutbox: AppendWorkTimeEntryOutboxTx,
	},
		planningfixture.WithProjectEvents(planningkit.ProjectEventWriterFunc(func(ctx context.Context, tx *sql.Tx, actor planningkit.Actor, projectID, eventType, resourceType, resourceID string, revision int64, details any) error {
			if repo != nil {
				ctx = repo.withNotificationWriter(ctx)
			}
			if svc != nil && planningkit.WriterFrom(ctx).PlanCore == nil {
				ctx = planningkit.WithWriter(ctx, svc.Writer())
			}
			return AppendPlanningProjectEventTx(ctx, tx, actor, projectID, eventType, resourceType, resourceID, revision, details)
		})),
		planningfixture.WithWorkItemWriter(workitemfixture.DomainWriter()),
		planningfixture.WithDateRuleBindingsCollaborators(planningfixture.DateRuleBindingsCollaborators{
			VerifyEndpoint: func(ctx context.Context, tx *sql.Tx, actor planningkit.Actor, endpoint planningkit.CrossProjectPlanEndpoint, write bool) (planningkit.DateRuleBindingVersion, error) {
				return svc.VerifyEndpoint(ctx, tx, actor, endpoint, write)
			},
		}),
		planningfixture.WithPersonalPlanCollaborators(planningfixture.PersonalPlanCollaborators{
			LoadContext: LoadRecordNodePersonalPlanContextTx,
		}),
	)
	return svc
}

// PlanningServiceForTest composes the extracted planning domain alongside a Store test fixture.
func PlanningServiceForTest(repo *Store) *planningfixture.Service {
	svc := newBarePlanningServiceForTest(repo)
	if repo != nil {
		if repo.workItemWriter.RecordPipeline != nil {
			w := workitemfixture.DomainWriter()
			w.RecordPipeline = repo.workItemWriter.RecordPipeline
			svc.BindWorkItemWriter(w)
		} else {
			workItems := workItemServiceForTestWithPlanning(repo, svc)
			svc.BindWorkItemWriter(workItems.Writer())
		}
	}
	return svc
}

// PlanningSubjectForTest converts a Store fixture principal into an authz.Subject.
func PlanningSubjectForTest(principal Principal) authz.Subject {
	return planningfixture.Subject(principal.TenantID, principal.MemberID, principal.AppID, principal.InstallationID)
}

// PlanningActorForTest converts a Store fixture principal into a planningkit.Actor.
func PlanningActorForTest(principal Principal) planningkit.Actor {
	subject, err := principal.AuthorizationSubject()
	if principal.IsApplication() && err != nil {
		subject = planningfixture.Subject(principal.TenantID, principal.MemberID, principal.AppID, principal.InstallationID)
	}
	bearer, _ := principal.InstallationBearer()
	return planningkit.Actor{Subject: subject, Bearer: bearer, RequestID: principal.RequestID}
}

// PlanningTestHarness adapts a Store fixture principal to the extracted planningfixture.Service for integration tests.
type PlanningTestHarness struct {
	repo    *Store
	Service *planningfixture.Service
}

// PlanningForTest constructs a PlanningTestHarness backed by repo's database and planning collaborators.
func PlanningForTest(repo *Store) PlanningTestHarness {
	return PlanningTestHarness{repo: repo, Service: PlanningServiceForTest(repo)}
}

func (h PlanningTestHarness) bindCtx(ctx context.Context) context.Context {
	if h.repo != nil {
		return h.repo.withNotificationWriter(ctx)
	}
	return ctx
}

func (h PlanningTestHarness) TenantWorkCalendar(ctx context.Context, actor Principal) (planningfixture.TenantWorkCalendar, error) {
	return h.Service.TenantWorkCalendar(h.bindCtx(ctx), PlanningSubjectForTest(actor))
}

func (h PlanningTestHarness) UpdateTenantWorkCalendar(ctx context.Context, actor Principal, input planningfixture.TenantWorkCalendar) (planningfixture.TenantWorkCalendar, error) {
	return h.Service.UpdateTenantWorkCalendar(h.bindCtx(ctx), PlanningSubjectForTest(actor), actor.RequestID, input)
}

func (h PlanningTestHarness) PreviewTenantWorkCalendar(ctx context.Context, actor Principal, input planningfixture.WorkCalendarPreviewInput) (planningfixture.WorkCalendarPreview, error) {
	return h.Service.PreviewTenantWorkCalendar(h.bindCtx(ctx), PlanningSubjectForTest(actor), input)
}

func (h PlanningTestHarness) PlanningTeams(ctx context.Context, actor Principal, spaceID string) ([]planningfixture.PlanningTeamSummary, error) {
	return h.Service.PlanningTeams(h.bindCtx(ctx), PlanningSubjectForTest(actor), spaceID)
}

func (h PlanningTestHarness) PlanningTeam(ctx context.Context, actor Principal, teamID string) (planningfixture.PlanningTeam, error) {
	return h.Service.PlanningTeam(h.bindCtx(ctx), PlanningSubjectForTest(actor), teamID)
}

func (h PlanningTestHarness) CreatePlanningTeam(ctx context.Context, actor Principal, input planningfixture.CreatePlanningTeamInput) (planningfixture.PlanningTeam, error) {
	return h.Service.CreatePlanningTeam(h.bindCtx(ctx), PlanningSubjectForTest(actor), actor.RequestID, input)
}

func (h PlanningTestHarness) UpdatePlanningTeam(ctx context.Context, actor Principal, teamID string, input planningfixture.UpdatePlanningTeamInput) (planningfixture.PlanningTeam, error) {
	return h.Service.UpdatePlanningTeam(h.bindCtx(ctx), PlanningSubjectForTest(actor), actor.RequestID, teamID, input)
}

func (h PlanningTestHarness) MyWorkTime(ctx context.Context, actor Principal, input planningfixture.WorkTimeEntryListInput) (planningfixture.MyWorkTimeOverview, error) {
	return h.Service.MyWorkTime(h.bindCtx(ctx), PlanningSubjectForTest(actor), input)
}

func (h PlanningTestHarness) ListWorkTimeEntries(ctx context.Context, actor Principal, projectID, recordID string, input planningfixture.WorkTimeEntryListInput) (planningfixture.WorkTimeEntryPage, error) {
	return h.Service.ListWorkTimeEntries(h.bindCtx(ctx), PlanningSubjectForTest(actor), projectID, recordID, input)
}

func (h PlanningTestHarness) WorkTimeSummary(ctx context.Context, actor Principal, projectID, recordID string, input planningfixture.WorkTimeSummaryInput) (planningfixture.WorkTimeSummary, error) {
	return h.Service.WorkTimeSummary(h.bindCtx(ctx), PlanningSubjectForTest(actor), projectID, recordID, input)
}

func (h PlanningTestHarness) CreateWorkTimeEntry(ctx context.Context, actor Principal, projectID, recordID string, input planningfixture.CreateWorkTimeEntryInput, idempotencyKey string) (planningfixture.WorkTimeEntry, error) {
	return h.Service.CreateWorkTimeEntry(h.bindCtx(ctx), PlanningSubjectForTest(actor), actor.RequestID, projectID, recordID, input, idempotencyKey)
}

func (h PlanningTestHarness) UpdateWorkTimeEntry(ctx context.Context, actor Principal, projectID, recordID, entryID string, input planningfixture.UpdateWorkTimeEntryInput) (planningfixture.WorkTimeEntry, error) {
	return h.Service.UpdateWorkTimeEntry(h.bindCtx(ctx), PlanningSubjectForTest(actor), actor.RequestID, projectID, recordID, entryID, input)
}

func (h PlanningTestHarness) VoidWorkTimeEntry(ctx context.Context, actor Principal, projectID, recordID, entryID string, revision int64) (planningfixture.WorkTimeEntry, error) {
	return h.Service.VoidWorkTimeEntry(h.bindCtx(ctx), PlanningSubjectForTest(actor), actor.RequestID, projectID, recordID, entryID, revision)
}

func (h PlanningTestHarness) ProjectCrossProjectDateRuleBindings(ctx context.Context, actor Principal, projectID string) (planningfixture.ProjectCrossProjectDateRuleBindings, error) {
	return h.Service.ProjectCrossProjectDateRuleBindings(h.bindCtx(ctx), PlanningActorForTest(actor), projectID)
}

func (h PlanningTestHarness) ReplaceProjectCrossProjectDateRuleBindings(ctx context.Context, actor Principal, projectID string, input planningfixture.ReplaceProjectCrossProjectDateRuleBindingsInput) (planningfixture.ProjectCrossProjectDateRuleBindings, error) {
	return h.Service.ReplaceProjectCrossProjectDateRuleBindings(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, input)
}

func (h PlanningTestHarness) GetRecordNodePersonalPlan(ctx context.Context, actor Principal, projectID, recordID, nodeID string) (planningfixture.RecordNodePersonalPlan, error) {
	return h.Service.GetRecordNodePersonalPlan(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, nodeID)
}

func (h PlanningTestHarness) UpdateRecordNodePersonalPlan(ctx context.Context, actor Principal, projectID, recordID, nodeID string, input planningfixture.UpdateRecordNodePersonalPlanInput) (planningfixture.RecordNodePersonalPlan, error) {
	return h.Service.UpdateRecordNodePersonalPlan(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, nodeID, input)
}

// Phase 1 migrated planning commands on PlanningTestHarness.

func (h PlanningTestHarness) TaskTemplates(ctx context.Context, actor Principal, projectID string) ([]TaskTemplate, error) {
	catalog, err := h.TaskTemplateCatalog(ctx, actor, projectID)
	return catalog.Items, err
}

func (h PlanningTestHarness) TaskTemplateCatalog(ctx context.Context, actor Principal, projectID string) (TaskTemplateCatalog, error) {
	catalog, err := h.Service.TaskTemplateCatalog(h.bindCtx(ctx), PlanningActorForTest(actor), projectID)
	if err != nil {
		return TaskTemplateCatalog{}, err
	}
	return TaskTemplateCatalog{
		Items:                  catalog.Items,
		ConfigRevision:         catalog.ConfigRevision,
		UnavailableTemplateIDs: catalog.UnavailableTemplateIDs,
	}, nil
}

func (h PlanningTestHarness) PreviewTaskTemplateSchedule(ctx context.Context, actor Principal, projectID, recordID, templateID string, input TaskTemplateScheduleInput) (TaskTemplateSchedulePreview, error) {
	preview, err := h.Service.PreviewTaskTemplateSchedule(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, templateID, input)
	if err != nil {
		return TaskTemplateSchedulePreview{}, err
	}
	items := make([]TaskTemplateScheduleItem, len(preview.Items))
	for i, item := range preview.Items {
		items[i] = TaskTemplateScheduleItem{
			ItemID:      item.ItemID,
			Title:       item.Title,
			OwnerNodeID: item.OwnerNodeID,
			Schedule:    Schedule(item.Schedule),
		}
	}
	return TaskTemplateSchedulePreview{
		ConfigRevision:   preview.ConfigRevision,
		CalendarRevision: preview.CalendarRevision,
		Items:            items,
	}, nil
}

func toPlanningKitApplyTaskTemplateInput(input ApplyTaskTemplateInput) planningfixture.ApplyTaskTemplateInput {
	assignments := make(map[string]planningfixture.TaskTemplateItemAssignments, len(input.ItemAssignments))
	for k, v := range input.ItemAssignments {
		assignments[k] = planningfixture.TaskTemplateItemAssignments{
			AssigneeIDs:     v.AssigneeIDs,
			RoleAssignments: v.RoleAssignments,
		}
	}
	if input.ItemAssignments == nil {
		assignments = nil
	}
	return planningfixture.ApplyTaskTemplateInput{
		ExpectedConfigRevision:                input.ExpectedConfigRevision,
		ExpectedRoleDefaultsRevision:          input.ExpectedRoleDefaultsRevision,
		AnchorDate:                            input.AnchorDate,
		AssigneeIDs:                           input.AssigneeIDs,
		ItemAssignments:                       assignments,
		ItemValues:                            input.ItemValues,
		ScheduleDirection:                     input.ScheduleDirection,
		ExpectedCalendarRevision:              input.ExpectedCalendarRevision,
		ExpectedBusinessLineDirectoryRevision: input.ExpectedBusinessLineDirectoryRevision,
	}
}

func toPlanningKitSettings(in RecordPlanSettings) planningkit.RecordPlanSettings {
	nodes := make([]planningkit.RecordPlanNodeSchedule, len(in.NodeSchedules))
	for i, n := range in.NodeSchedules {
		nodes[i] = planningkit.RecordPlanNodeSchedule{
			NodeID: n.NodeID,
			Schedule: planningkit.Schedule{
				StartDate:       n.Schedule.StartDate,
				DueDate:         n.Schedule.DueDate,
				EstimateMinutes: n.Schedule.EstimateMinutes,
			},
		}
	}
	return planningkit.RecordPlanSettings{
		Revision:      in.Revision,
		RevisionToken: in.RevisionToken,
		NodeSchedules: nodes,
		Milestones:    in.Milestones,
	}
}

func fromPlanningKitSettings(in planningkit.RecordPlanSettings) RecordPlanSettings {
	nodes := make([]RecordPlanNodeSchedule, len(in.NodeSchedules))
	for i, n := range in.NodeSchedules {
		nodes[i] = RecordPlanNodeSchedule{
			NodeID: n.NodeID,
			Schedule: Schedule{
				StartDate:       n.Schedule.StartDate,
				DueDate:         n.Schedule.DueDate,
				EstimateMinutes: n.Schedule.EstimateMinutes,
			},
		}
	}
	return RecordPlanSettings{
		Revision:      in.Revision,
		RevisionToken: in.RevisionToken,
		NodeSchedules: nodes,
		Milestones:    in.Milestones,
	}
}

func (h PlanningTestHarness) ApplyTaskTemplate(ctx context.Context, actor Principal, projectID, recordID, templateID string, input ApplyTaskTemplateInput) (ApplyTaskTemplateResult, error) {
	res, err := h.Service.ApplyTaskTemplate(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, templateID, toPlanningKitApplyTaskTemplateInput(input))
	if err != nil {
		return ApplyTaskTemplateResult{}, err
	}
	items := make([]Record, len(res.Items))
	for i, rec := range res.Items {
		items[i] = storeRecordFromWorkItem(rec)
	}
	return ApplyTaskTemplateResult{Items: items, CalendarRevision: res.CalendarRevision}, nil
}

func (h PlanningTestHarness) ListRecordNodeTasks(ctx context.Context, actor Principal, projectID, recordID, nodeID string) (RecordNodeTasks, error) {
	return h.Service.ListRecordNodeTasks(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, nodeID)
}

func (h PlanningTestHarness) GetRecordTaskNodeBinding(ctx context.Context, actor Principal, projectID, recordID, taskID string) (RecordTaskNodeBinding, error) {
	return h.Service.GetRecordTaskNodeBinding(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, taskID)
}

func (h PlanningTestHarness) SetRecordTaskNode(ctx context.Context, actor Principal, projectID, recordID, taskID string, input SetRecordTaskNodeInput) (RecordTaskNodeBinding, error) {
	return h.Service.SetRecordTaskNode(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, taskID, input)
}

func fromPlanningDomainRecordPlan(in planningfixture.RecordPlan) RecordPlan {
	var pending *RecordPlanPendingDateRules
	if in.PendingCrossProjectDateRules != nil {
		copied := RecordPlanPendingDateRules{
			Since:       in.PendingCrossProjectDateRules.Since,
			NeedsReview: in.PendingCrossProjectDateRules.NeedsReview,
			Revision:    PendingDateRuleRevision(in.PendingCrossProjectDateRules.Revision),
		}
		pending = &copied
	}
	return RecordPlan{
		RecordID:         in.RecordID,
		RecordRevision:   in.RecordRevision,
		WorkItemRevision: WorkItemRevision(in.WorkItemRevision),
		CanEdit:          in.CanEdit,
		CanPublishDirect: in.CanPublishDirect,
		Settings: RecordPlanSettingsView{
			RecordPlanSettings: fromPlanningKitSettings(in.Settings.RecordPlanSettings),
			FullRevision:       in.Settings.FullRevision,
		},
		Rows:                         in.Rows,
		Truncated:                    in.Truncated,
		DateRules:                    in.DateRules,
		DateRulesOverridden:          in.DateRulesOverridden,
		CrossProjectDateRulePresets:  in.CrossProjectDateRulePresets,
		PendingCrossProjectDateRules: pending,
		CriticalPath:                 in.CriticalPath,
		Baseline:                     in.Baseline,
		BaselinePartial:              in.BaselinePartial,
	}
}

func (h PlanningTestHarness) RecordPlan(ctx context.Context, actor Principal, projectID, recordID string) (RecordPlan, error) {
	plan, err := h.Service.RecordPlan(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID)
	if err != nil {
		return RecordPlan{}, err
	}
	return fromPlanningDomainRecordPlan(plan), nil
}

func (h PlanningTestHarness) RecordPlanWithOptions(ctx context.Context, actor Principal, projectID, recordID string, options RecordPlanOptions) (RecordPlan, error) {
	plan, err := h.Service.RecordPlanWithOptions(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, options)
	if err != nil {
		return RecordPlan{}, err
	}
	return fromPlanningDomainRecordPlan(plan), nil
}

func (h PlanningTestHarness) RecordPlanActivityRevision(ctx context.Context, actor Principal, projectID, recordID, activityID string) (RecordPlanActivityRevisionResult, error) {
	return h.Service.RecordPlanActivityRevision(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, activityID)
}

func (h PlanningTestHarness) UpdateRecordPlan(ctx context.Context, actor Principal, projectID, recordID string, input UpdateRecordPlanInput) (RecordPlanSettings, error) {
	res, err := h.Service.UpdateRecordPlan(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, planningfixture.UpdateRecordPlanInput{
		RecordRevision:     planningkit.WorkItemRevision(input.RecordRevision),
		SettingsRevision:   input.SettingsRevision,
		RecordPlanSettings: toPlanningKitSettings(input.RecordPlanSettings),
	})
	if err != nil {
		return RecordPlanSettings{}, err
	}
	return fromPlanningKitSettings(res), nil
}

func (h PlanningTestHarness) UpdateRecordPlanTaskDependencies(ctx context.Context, actor Principal, projectID, recordID, taskID string, input UpdateRecordPlanTaskDependenciesInput) (RecordPlanTaskDependencyResult, error) {
	return h.Service.UpdateRecordPlanTaskDependencies(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, taskID, input)
}

func (h PlanningTestHarness) UpdateRecordPlanActivityDependencies(ctx context.Context, actor Principal, projectID, recordID string, input UpdateRecordPlanActivityDependenciesInput) (RecordPlanActivityDependencyResult, error) {
	return h.Service.UpdateRecordPlanActivityDependencies(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, input)
}

func (h PlanningTestHarness) UpdateRecordPlanDateRules(ctx context.Context, actor Principal, projectID, recordID string, input UpdateRecordPlanDateRulesInput) (UpdateRecordPlanDateRulesResult, error) {
	return h.Service.UpdateRecordPlanDateRules(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, planningfixture.UpdateRecordPlanDateRulesInput{
		RecordRevision: planningkit.WorkItemRevision(input.RecordRevision),
		Revision:       input.Revision,
		Rules:          input.Rules,
	})
}

func (h PlanningTestHarness) ListRecordPlanBaselines(ctx context.Context, actor Principal, projectID, recordID string) (RecordPlanBaselineList, error) {
	return h.Service.ListRecordPlanBaselines(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID)
}

func (h PlanningTestHarness) RecordPlanBaseline(ctx context.Context, actor Principal, projectID, recordID, baselineID string) (RecordPlanBaseline, error) {
	return h.Service.RecordPlanBaseline(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, baselineID)
}

func (h PlanningTestHarness) CreateRecordPlanBaseline(ctx context.Context, actor Principal, projectID, recordID string, input CreateRecordPlanBaselineInput) (RecordPlanBaselineSummary, error) {
	return h.Service.CreateRecordPlanBaseline(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, input)
}

func (h PlanningTestHarness) UpdateRecordPlanBaseline(ctx context.Context, actor Principal, projectID, recordID, baselineID string, input UpdateRecordPlanBaselineInput) (RecordPlanBaselineSummary, error) {
	return h.Service.UpdateRecordPlanBaseline(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, baselineID, input)
}

func (h PlanningTestHarness) DeleteRecordPlanBaseline(ctx context.Context, actor Principal, projectID, recordID, baselineID string) error {
	return h.Service.DeleteRecordPlanBaseline(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, baselineID)
}

func (h PlanningTestHarness) BatchCreateRecordPlanBaselines(ctx context.Context, actor Principal, projectID string, input BatchCreateRecordPlanBaselinesInput) (BatchCreateRecordPlanBaselinesResult, error) {
	return h.Service.BatchCreateRecordPlanBaselines(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, input)
}

func (h PlanningTestHarness) CompareRecordPlanBaselines(ctx context.Context, actor Principal, projectID, recordID string, input CompareRecordPlanBaselinesInput) (RecordPlanBaselineCompareResult, error) {
	return h.Service.CompareRecordPlanBaselines(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, input)
}

func (h PlanningTestHarness) RecordPlanDraft(ctx context.Context, actor Principal, projectID, recordID string) (RecordPlanDraft, error) {
	return h.Service.RecordPlanDraft(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID)
}

func (h PlanningTestHarness) SaveRecordPlanDraft(ctx context.Context, actor Principal, projectID, recordID string, input SaveRecordPlanDraftInput) (RecordPlanDraft, error) {
	return h.Service.SaveRecordPlanDraft(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, input)
}

func (h PlanningTestHarness) ResetRecordPlanDraft(ctx context.Context, actor Principal, projectID, recordID string, input ResetRecordPlanDraftInput) (RecordPlanDraft, error) {
	return h.Service.ResetRecordPlanDraft(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, input)
}

func (h PlanningTestHarness) PreviewRecordPlanDraft(ctx context.Context, actor Principal, projectID, recordID string, input PreviewRecordPlanDraftInput) (RecordPlanDraftPreview, error) {
	return h.Service.PreviewRecordPlanDraft(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, input)
}

func (h PlanningTestHarness) PublishRecordPlanDraft(ctx context.Context, actor Principal, projectID, recordID string, input PublishRecordPlanDraftInput) (RecordPlanDraftPublishResult, error) {
	return planningfixture.ScheduleCommands(h.repo.db, h.Service).PublishRecordPlanDraft(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, input)
}

func (h PlanningTestHarness) ListCrossProjectPlanDependencies(ctx context.Context, actor Principal, projectID, rootID string, input CrossProjectPlanDependencyQuery) (CrossProjectPlanDependencyPage, error) {
	return h.Service.ListCrossProjectPlanDependencies(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, rootID, input)
}

func (h PlanningTestHarness) UpdateCrossProjectPlanDependency(ctx context.Context, actor Principal, projectID, rootID string, input UpdateCrossProjectPlanDependencyInput) (RecordPlanActivityDependencyResult, error) {
	return h.Service.UpdateCrossProjectPlanDependency(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, rootID, input)
}

func (h PlanningTestHarness) ListCrossProjectPlanDateRules(ctx context.Context, actor Principal, projectID, rootID string, input CrossProjectPlanDateRuleQuery) (CrossProjectPlanDateRulePage, error) {
	return h.Service.ListCrossProjectPlanDateRules(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, rootID, input)
}

func (h PlanningTestHarness) UpdateCrossProjectPlanDateRule(ctx context.Context, actor Principal, projectID, rootID string, input UpdateCrossProjectPlanDateRuleInput) (RecordPlanActivityDependencyResult, error) {
	return h.Service.UpdateCrossProjectPlanDateRule(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, rootID, input)
}

func (h PlanningTestHarness) ApplyRecordPlanCrossProjectDateRulePresets(ctx context.Context, actor Principal, projectID, rootID string, input ApplyRecordPlanCrossProjectDateRulePresetsInput) (RecordPlanCrossProjectDateRulePresetsResult, error) {
	res, err := h.Service.ApplyRecordPlanCrossProjectDateRulePresets(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, rootID, planningfixture.ApplyRecordPlanCrossProjectDateRulePresetsInput{
		Revision: planningkit.WorkItemRevision(input.Revision),
		Bindings: input.Bindings,
		Plans:    input.Plans,
	})
	if err != nil {
		return RecordPlanCrossProjectDateRulePresetsResult{}, err
	}
	return RecordPlanCrossProjectDateRulePresetsResult{
		RecordID:         res.RecordID,
		Revision:         res.Revision,
		WorkItemRevision: WorkItemRevision(res.WorkItemRevision),
		ChangedCount:     res.ChangedCount,
	}, nil
}

func (h PlanningTestHarness) ApplyRecordPlanPendingDateRules(ctx context.Context, actor Principal, projectID, recordID string, revision PendingDateRuleRevision) error {
	return h.Service.ApplyRecordPlanPendingDateRules(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, revision)
}

func (h PlanningTestHarness) DiscoverRecordPlanScheduleScope(ctx context.Context, actor Principal, projectID, recordID string) (RecordPlanScheduleScope, error) {
	return h.Service.DiscoverRecordPlanScheduleScope(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID)
}

func (h PlanningTestHarness) PreviewRecordPlanSchedule(ctx context.Context, actor Principal, projectID, recordID string, input RecordPlanScheduleInput) (RecordPlanSchedulePreview, error) {
	return h.Service.PreviewRecordPlanSchedule(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, input)
}

func (h PlanningTestHarness) ApplyRecordPlanSchedule(ctx context.Context, actor Principal, projectID, recordID string, input ApplyRecordPlanScheduleInput) (RecordPlanScheduleApplyResult, error) {
	return h.Service.ApplyRecordPlanSchedule(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, input)
}

func (h PlanningTestHarness) UndoRecordPlanSchedule(ctx context.Context, actor Principal, projectID, recordID, applicationID string) (RecordPlanScheduleApplyResult, error) {
	return h.Service.UndoRecordPlanSchedule(h.bindCtx(ctx), PlanningActorForTest(actor), projectID, recordID, applicationID)
}

func (h PlanningTestHarness) PreviewCrossProjectPlanSchedule(ctx context.Context, actor Principal, input CrossProjectPlanScheduleInput) (CrossProjectPlanSchedulePreview, error) {
	return h.Service.PreviewCrossProjectPlanSchedule(h.bindCtx(ctx), PlanningActorForTest(actor), input)
}

func (h PlanningTestHarness) ApplyCrossProjectPlanSchedule(ctx context.Context, actor Principal, input ApplyCrossProjectPlanScheduleInput) (CrossProjectPlanScheduleApplyResult, error) {
	return planningfixture.ScheduleCommands(h.repo.db, h.Service).ApplyCrossProjectPlanSchedule(h.bindCtx(ctx), PlanningActorForTest(actor), input)
}

func (h PlanningTestHarness) UndoCrossProjectPlanSchedule(ctx context.Context, actor Principal, applicationID string) (CrossProjectPlanScheduleApplyResult, error) {
	return h.Service.UndoCrossProjectPlanSchedule(h.bindCtx(ctx), PlanningActorForTest(actor), applicationID)
}

func (h PlanningTestHarness) RunNextCrossProjectNodeStart(ctx context.Context) (bool, error) {
	return h.Service.RunNextCrossProjectNodeStart(h.bindCtx(ctx))
}
