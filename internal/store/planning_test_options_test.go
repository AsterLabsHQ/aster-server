package store

import (
	"context"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/testworld/planningfixture"
)

// PlanningServiceForTest composes the extracted planning domain alongside a Store test fixture.
func PlanningServiceForTest(repo *Store) *planningfixture.Service {
	return planningfixture.New(repo.db, planningfixture.WorkTimeCollaborators{
		AuthorizeRecordRead:       AuthorizeWorkTimeRecordReadTx,
		AuthorizeSummaryRead:      AuthorizeWorkTimeSummaryReadTx,
		AuthorizeWrite:            AuthorizeWorkTimeWriteTx,
		LookupIdempotency:         LookupWorkTimeIdempotencyTx,
		SaveIdempotency:           SaveWorkTimeIdempotencyTx,
		AppendWorkTimeEntryOutbox: AppendWorkTimeEntryOutboxTx,
	})
}

// PlanningSubjectForTest converts a Store fixture principal into an authz.Subject.
func PlanningSubjectForTest(principal Principal) authz.Subject {
	return planningfixture.Subject(principal.TenantID, principal.MemberID, principal.AppID, principal.InstallationID)
}

// PlanningTestHarness adapts a Store fixture principal to the extracted planningfixture.Service for integration tests.
type PlanningTestHarness struct {
	Service *planningfixture.Service
}

// PlanningForTest constructs a PlanningTestHarness backed by repo's database and work-time collaborators.
func PlanningForTest(repo *Store) PlanningTestHarness {
	return PlanningTestHarness{Service: PlanningServiceForTest(repo)}
}

func (h PlanningTestHarness) TenantWorkCalendar(ctx context.Context, actor Principal) (planningfixture.TenantWorkCalendar, error) {
	return h.Service.TenantWorkCalendar(ctx, PlanningSubjectForTest(actor))
}

func (h PlanningTestHarness) UpdateTenantWorkCalendar(ctx context.Context, actor Principal, input planningfixture.TenantWorkCalendar) (planningfixture.TenantWorkCalendar, error) {
	return h.Service.UpdateTenantWorkCalendar(ctx, PlanningSubjectForTest(actor), actor.RequestID, input)
}

func (h PlanningTestHarness) PreviewTenantWorkCalendar(ctx context.Context, actor Principal, input planningfixture.WorkCalendarPreviewInput) (planningfixture.WorkCalendarPreview, error) {
	return h.Service.PreviewTenantWorkCalendar(ctx, PlanningSubjectForTest(actor), input)
}

func (h PlanningTestHarness) PlanningTeams(ctx context.Context, actor Principal, spaceID string) ([]planningfixture.PlanningTeamSummary, error) {
	return h.Service.PlanningTeams(ctx, PlanningSubjectForTest(actor), spaceID)
}

func (h PlanningTestHarness) PlanningTeam(ctx context.Context, actor Principal, teamID string) (planningfixture.PlanningTeam, error) {
	return h.Service.PlanningTeam(ctx, PlanningSubjectForTest(actor), teamID)
}

func (h PlanningTestHarness) CreatePlanningTeam(ctx context.Context, actor Principal, input planningfixture.CreatePlanningTeamInput) (planningfixture.PlanningTeam, error) {
	return h.Service.CreatePlanningTeam(ctx, PlanningSubjectForTest(actor), actor.RequestID, input)
}

func (h PlanningTestHarness) UpdatePlanningTeam(ctx context.Context, actor Principal, teamID string, input planningfixture.UpdatePlanningTeamInput) (planningfixture.PlanningTeam, error) {
	return h.Service.UpdatePlanningTeam(ctx, PlanningSubjectForTest(actor), actor.RequestID, teamID, input)
}

func (h PlanningTestHarness) MyWorkTime(ctx context.Context, actor Principal, input planningfixture.WorkTimeEntryListInput) (planningfixture.MyWorkTimeOverview, error) {
	return h.Service.MyWorkTime(ctx, PlanningSubjectForTest(actor), input)
}

func (h PlanningTestHarness) ListWorkTimeEntries(ctx context.Context, actor Principal, projectID, recordID string, input planningfixture.WorkTimeEntryListInput) (planningfixture.WorkTimeEntryPage, error) {
	return h.Service.ListWorkTimeEntries(ctx, PlanningSubjectForTest(actor), projectID, recordID, input)
}

func (h PlanningTestHarness) WorkTimeSummary(ctx context.Context, actor Principal, projectID, recordID string, input planningfixture.WorkTimeSummaryInput) (planningfixture.WorkTimeSummary, error) {
	return h.Service.WorkTimeSummary(ctx, PlanningSubjectForTest(actor), projectID, recordID, input)
}

func (h PlanningTestHarness) CreateWorkTimeEntry(ctx context.Context, actor Principal, projectID, recordID string, input planningfixture.CreateWorkTimeEntryInput, idempotencyKey string) (planningfixture.WorkTimeEntry, error) {
	return h.Service.CreateWorkTimeEntry(ctx, PlanningSubjectForTest(actor), actor.RequestID, projectID, recordID, input, idempotencyKey)
}

func (h PlanningTestHarness) UpdateWorkTimeEntry(ctx context.Context, actor Principal, projectID, recordID, entryID string, input planningfixture.UpdateWorkTimeEntryInput) (planningfixture.WorkTimeEntry, error) {
	return h.Service.UpdateWorkTimeEntry(ctx, PlanningSubjectForTest(actor), actor.RequestID, projectID, recordID, entryID, input)
}

func (h PlanningTestHarness) VoidWorkTimeEntry(ctx context.Context, actor Principal, projectID, recordID, entryID string, revision int64) (planningfixture.WorkTimeEntry, error) {
	return h.Service.VoidWorkTimeEntry(ctx, PlanningSubjectForTest(actor), actor.RequestID, projectID, recordID, entryID, revision)
}
