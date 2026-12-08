package api_test

import (
	"context"
	"database/sql"
	"testing"

	"ones.local/backend/internal/api"
	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/domain/definition"
	domainidentity "ones.local/backend/internal/domain/identity"
	"ones.local/backend/internal/domain/review"
	domainsearch "ones.local/backend/internal/domain/search"
	domainviews "ones.local/backend/internal/domain/views"
	domainworkitem "ones.local/backend/internal/domain/workitem"
	"ones.local/backend/internal/planningkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/store"
	"ones.local/backend/internal/viewskit"
	"ones.local/backend/internal/workitemkit"
)

func newIdentityTestRepository(db *sql.DB, options ...store.StoreOption) (*store.Store, *domainidentity.Service) {
	tx := platformdb.NewTxManager(db)
	identity := domainidentity.NewService(tx,
		domainidentity.WithProjectMemberDeactivation(api.NewDefinitionService(tx, nil).ApplyProjectMemberDeactivation))
	repo := store.New(db, append(options,
		store.WithProjectRecordFlowWriter(definition.RecordFlowWriter()),
		store.WithReviewWriter(review.Writer()),
		store.WithSearchWriter(domainsearch.Writer()),
		store.WithWorkItemWriter(domainworkitem.Writer()),
		store.WithPlanningWriter(api.NewPlanningService(tx).Writer()),
	)...)
	return repo, identity
}

func identityTestSubject(t *testing.T, actor store.Principal) authz.Subject {
	t.Helper()
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	return subject
}

func newDefinitionTestService(db *sql.DB, identities *domainidentity.Service, opts ...definition.Option) *definition.Service {
	return api.NewDefinitionService(platformdb.NewTxManager(db), identities, opts...)
}

func definitionActorForAPITest(t *testing.T, principal store.Principal) definition.Actor {
	t.Helper()
	subject, err := principal.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	bearer, _ := principal.InstallationBearer()
	return definition.Actor{Subject: subject, Bearer: bearer, RequestID: principal.RequestID}
}

func newViewsTestService(db *sql.DB, holidays ...store.RegionalHolidayReader) *domainviews.Service {
	var holidayReader store.RegionalHolidayReader
	if len(holidays) > 0 {
		holidayReader = holidays[0]
	}
	return api.NewViewsService(platformdb.NewTxManager(db), holidayReader)
}

func viewsActorForAPITest(t *testing.T, principal store.Principal) viewskit.Actor {
	t.Helper()
	return store.ViewsActor(principal)
}

func newWorkItemTestService(db *sql.DB, repo *store.Store) *domainworkitem.Service {
	return api.NewWorkItemService(platformdb.NewTxManager(db), repo)
}

func workItemActorForAPITest(t *testing.T, principal store.Principal) workitemkit.Actor {
	t.Helper()
	subject, err := principal.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	bearer, _ := principal.InstallationBearer()
	return workitemkit.Actor{Subject: subject, Bearer: bearer, RequestID: principal.RequestID}
}

func planningActorForAPITest(t *testing.T, principal store.Principal) planningkit.Actor {
	t.Helper()
	subject, err := principal.AuthorizationSubject()
	if err != nil {
		t.Fatal(err)
	}
	bearer, _ := principal.InstallationBearer()
	return planningkit.Actor{Subject: subject, Bearer: bearer, RequestID: principal.RequestID}
}

func apiTestScheduleToWorkItem(in *store.Schedule) *domainworkitem.Schedule {
	if in == nil {
		return nil
	}
	copied := domainworkitem.Schedule{
		StartDate:       in.StartDate,
		DueDate:         in.DueDate,
		EstimateMinutes: in.EstimateMinutes,
	}
	return &copied
}

func apiTestRecordFromWorkItem(in domainworkitem.Record) store.Record {
	var schedule *store.Schedule
	if in.Schedule != nil {
		copied := store.Schedule{
			StartDate:       in.Schedule.StartDate,
			DueDate:         in.Schedule.DueDate,
			EstimateMinutes: in.Schedule.EstimateMinutes,
		}
		schedule = &copied
	}
	var taskTemplateApp *store.CreatedTaskTemplateApplication
	if in.TaskTemplateApplication != nil {
		copied := store.CreatedTaskTemplateApplication{
			TemplateID: in.TaskTemplateApplication.TemplateID,
			TaskIDs:    in.TaskTemplateApplication.TaskIDs,
		}
		taskTemplateApp = &copied
	}
	return store.Record{
		ID:                      in.ID,
		Parent:                  in.Parent,
		ChildCount:              in.ChildCount,
		DisplayCode:             in.DisplayCode,
		TypeID:                  in.TypeID,
		BusinessLineID:          in.BusinessLineID,
		Title:                   in.Title,
		Status:                  in.Status,
		Values:                  in.Values,
		WorkItemRevision:        store.WorkItemRevision(in.WorkItemRevision),
		Revision:                in.Revision,
		OwnerID:                 in.OwnerID,
		AssigneeIDs:             in.AssigneeIDs,
		PredecessorIDs:          in.PredecessorIDs,
		Workflow:                in.Workflow,
		Schedule:                schedule,
		ArchivedAt:              in.ArchivedAt,
		WorkflowID:              in.WorkflowID,
		RoleAssignments:         in.RoleAssignments,
		FlowTransitions:         in.FlowTransitions,
		RoleDefinitions:         in.RoleDefinitions,
		HasNodeFlow:             in.HasNodeFlow,
		HasNewWorkflowVersion:   in.HasNewWorkflowVersion,
		TaskTemplateApplication: taskTemplateApp,
	}
}

func createAPITestRecord(t *testing.T, workItems *domainworkitem.Service, ctx context.Context, actor store.Principal, projectID string, input store.CreateRecordInput, key string) (store.Record, error) {
	t.Helper()
	rec, err := workItems.CreateRecord(ctx, workItemActorForAPITest(t, actor), projectID, domainworkitem.CreateWorkItemInput{
		ExpectedConfigRevision:                  input.ExpectedConfigRevision,
		ExpectedWorkflowID:                      input.ExpectedWorkflowID,
		ExpectedRoleDefaultsRevision:            input.ExpectedRoleDefaultsRevision,
		ExpectedCrossSpaceFieldBindingsRevision: input.ExpectedCrossSpaceFieldBindingsRevision,
		ExpectedBusinessLineDirectoryRevision:   input.ExpectedBusinessLineDirectoryRevision,
		TypeID:                                  input.TypeID,
		BusinessLineID:                          input.BusinessLineID,
		SkipBusinessLineDefault:                 input.SkipBusinessLineDefault,
		Title:                                   input.Title,
		Values:                                  input.Values,
		OwnerID:                                 input.OwnerID,
		OwnerNodeID:                             input.OwnerNodeID,
		AssigneeIDs:                             input.AssigneeIDs,
		Schedule:                                apiTestScheduleToWorkItem(input.Schedule),
		WorkflowID:                              input.WorkflowID,
		RoleAssignments:                         input.RoleAssignments,
		RoleAppearanceOverrides:                 input.RoleAppearanceOverrides,
		TaskTemplate:                            input.TaskTemplate,
		InitialLinks:                            input.InitialLinks,
		CrossSpaceFieldValues:                   input.CrossSpaceFieldValues,
		CrossSpaceRelatedView:                   input.CrossSpaceRelatedView,
	}, key)
	if err != nil {
		return store.Record{}, err
	}
	return apiTestRecordFromWorkItem(rec), nil
}

func updateAPITestRecord(t *testing.T, workItems *domainworkitem.Service, ctx context.Context, actor store.Principal, projectID, recordID string, input store.UpdateRecordInput) (store.Record, error) {
	t.Helper()
	rec, err := workItems.UpdateRecord(ctx, workItemActorForAPITest(t, actor), projectID, recordID, workitemkit.UpdateRecordTxInput{
		ExpectedConfigRevision:  input.ExpectedConfigRevision,
		Revision:                input.Revision,
		Title:                   input.Title,
		BusinessLineID:          input.BusinessLineID,
		Values:                  input.Values,
		Status:                  input.Status,
		AssigneeIDs:             input.AssigneeIDs,
		Schedule:                apiTestScheduleToWorkItem(input.Schedule),
		RoleAssignments:         input.RoleAssignments,
		RoleAppearanceOverrides: input.RoleAppearanceOverrides,
		TransitionValues:        input.TransitionValues,
	})
	if err != nil {
		return store.Record{}, err
	}
	return apiTestRecordFromWorkItem(rec), nil
}
