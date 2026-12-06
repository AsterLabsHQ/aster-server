// Package planningfixture connects integration tests to the planning domain.
package planningfixture

import (
	"context"
	"database/sql"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/planning"
	platformdb "ones.local/backend/internal/platform/db"
)

type (
	Service                     = planning.Service
	HolidayCalendarService      = planning.HolidayCalendarService
	WorkTimeCollaborators       = planning.WorkTimeCollaborators
	HolidayCalendar             = planning.HolidayCalendar
	HolidayCalendarDay          = planning.HolidayCalendarDay
	HolidayCalendarSummary      = planning.HolidayCalendarSummary
	ReplaceHolidayCalendarInput = planning.ReplaceHolidayCalendarInput
	RegionalHolidayEntry        = planning.RegionalHolidayEntry
	RegionalHolidayLookup       = planning.RegionalHolidayLookup
	TenantWorkCalendar          = planning.TenantWorkCalendar
	WorkCalendarRule            = planning.WorkCalendarRule
	WorkCalendarPreviewInput    = planning.WorkCalendarPreviewInput
	WorkCalendarDay             = planning.WorkCalendarDay
	WorkCalendarPreview         = planning.WorkCalendarPreview
	PlanningTeamSummary         = planning.PlanningTeamSummary
	PlanningTeam                = planning.PlanningTeam
	CreatePlanningTeamInput     = planning.CreatePlanningTeamInput
	UpdatePlanningTeamInput     = planning.UpdatePlanningTeamInput
	WorkTimeEntry               = planning.WorkTimeEntry
	CreateWorkTimeEntryInput    = planning.CreateWorkTimeEntryInput
	UpdateWorkTimeEntryInput    = planning.UpdateWorkTimeEntryInput
	WorkTimeEntryListInput      = planning.WorkTimeEntryListInput
	WorkTimeEntryPage           = planning.WorkTimeEntryPage
	MyWorkTimeOverview          = planning.MyWorkTimeOverview
	MyWorkTimeDay               = planning.MyWorkTimeDay
	MyWorkTimeEntry             = planning.MyWorkTimeEntry
	WorkTimeSummaryInput        = planning.WorkTimeSummaryInput
	WorkTimeSummary             = planning.WorkTimeSummary
	WorkTimeSummaryGroup        = planning.WorkTimeSummaryGroup
)

func New(conn *sql.DB, collaborators WorkTimeCollaborators) *Service {
	return planning.NewService(platformdb.NewTxManager(conn), collaborators)
}

func SeedBuiltinHolidayCalendars(ctx context.Context, tx *sql.Tx) error {
	return planning.SeedBuiltinHolidayCalendars(ctx, tx)
}

func LoadRegionalHolidayLookupTx(ctx context.Context, tx *sql.Tx, region string) (*RegionalHolidayLookup, error) {
	return planning.LoadRegionalHolidayLookupTx(ctx, tx, region)
}

func NormalizeTenantWorkCalendar(input TenantWorkCalendar) (TenantWorkCalendar, error) {
	return planning.NormalizeTenantWorkCalendar(input)
}

// Subject constructs an authz.Subject from test credentials without failing on
// intentionally malformed/application test inputs (mirrors Principal.AuthorizationSubject).
func Subject(tenantID, memberID, appID, installationID string) authz.Subject {
	if appID != "" || installationID != "" {
		if appID == "" {
			appID = "test-application"
		}
		if installationID == "" {
			installationID = "test-installation"
		}
		subject, err := authz.NewInstallationSubject(tenantID, appID, installationID)
		if err == nil {
			return subject
		}
		return authz.Subject{}
	}
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	if err == nil {
		return subject
	}
	return authz.Subject{}
}
