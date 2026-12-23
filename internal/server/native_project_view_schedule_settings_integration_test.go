package server_test

import (
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectScheduleViewScopedSettingsPreserveHiddenColumnsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	viewsReader := newTestViewsReader(t, db, repo)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	project, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "Timeline permissions"})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	definition := viewFixtureHierarchyDefinition()
	definition.Roles = []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "Reviewer"}}
	definition.Types[0].RoleIDs = []string{"reviewer"}
	for _, id := range []string{"private-a", "private-b"} {
		definition.Fields = append(definition.Fields, configmodel.ProjectField{ID: id, Key: id, Name: id, Kind: "text"})
		definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, configmodel.ProjectFieldBinding{FieldID: id, ReadRoleIDs: []string{"reviewer"}})
	}
	for _, id := range []string{"due", "private-due"} {
		definition.Fields = append(definition.Fields, configmodel.ProjectField{ID: id, Key: id, Name: id, Kind: "date"})
		binding := configmodel.ProjectFieldBinding{FieldID: id}
		if id == "private-due" {
			binding.ReadRoleIDs = []string{"reviewer"}
		}
		definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings, binding)
	}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	ordinary := []string{"__assignees"}
	rootColumns := []string{"__status", "private-a"}
	childColumns := []string{"private-a", "__type"}
	view, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, viewsmodel.ViewInput{
		Name: "Timeline", TypeID: "issue", Visibility: "shared", Mode: "tree", Columns: &ordinary,
		Tree: &viewsmodel.ProjectTreeViewSettings{TreeID: "delivery", Depth: 2},
		Schedule: &viewsmodel.ProjectViewScheduleSettings{Columns: &rootColumns,
			Levels:     []viewsmodel.ProjectViewScheduleLevel{{Level: 2, Columns: &childColumns}},
			NodeFilter: &viewsmodel.ProjectViewScheduleNodeFilter{Statuses: []string{"active"}}, ShowTasks: true, Layout: "gantt"},
		Access: &viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{{MemberID: editor.MemberID, Role: "collaborator"}}},
	})
	must(t, err)
	visible, err := viewsReader.View(ctx, editor, project.ID, view.ID)
	must(t, err)
	if !visible.CanEdit || !visible.CanQuery || !slices.Equal(*visible.Columns, ordinary) ||
		!slices.Equal(*visible.Schedule.Columns, []string{"__status"}) ||
		!slices.Equal(*visible.Schedule.Levels[0].Columns, []string{"__type"}) {
		t.Fatalf("scheduled display columns were not independently projected: %+v", visible)
	}
	edit := visible.ViewInput
	edit.Name = "Timeline renamed"
	editCols := []string{"__schedule"}
	edit.Schedule = &viewsmodel.ProjectViewScheduleSettings{Columns: &editCols,
		Levels: []viewsmodel.ProjectViewScheduleLevel{{Level: 2, Columns: &editCols}}, ShowTasks: true}
	updated, err := repo.Views.UpdateView(ctx, viewFixtureActor(t, editor), project.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: edit, Revision: visible.SettingsRevision})
	must(t, err)
	if !slices.Equal(*updated.Columns, ordinary) || !slices.Equal(*updated.Schedule.Columns, editCols) ||
		!slices.Equal(*updated.Schedule.Levels[0].Columns, editCols) || !slices.Equal(updated.Schedule.NodeFilter.Statuses, []string{"active"}) {
		t.Fatalf("editing known schedule columns modified independent settings: %+v", updated)
	}
	adminView, err := viewsReader.View(ctx, admin, project.ID, view.ID)
	must(t, err)
	if !slices.Equal(*adminView.Schedule.Columns, []string{"__schedule", "private-a"}) ||
		!slices.Equal(*adminView.Schedule.Levels[0].Columns, []string{"private-a", "__schedule"}) {
		t.Fatalf("scoped schedule column replacement lost protected slots: %+v", adminView.Schedule)
	}
	// A collaborator may choose the layout and the calendar dates, but only from
	// readable fields. A calendar on a protected field stays out of their reach.
	calendarEdit := func(actor testworld.Actor, schedule viewsmodel.ProjectViewScheduleSettings) (*viewsmodel.ProjectViewScheduleSettings, error) {
		t.Helper()
		current, err := viewsReader.View(ctx, actor, project.ID, view.ID)
		must(t, err)
		input := current.ViewInput
		schedule.ShowTasks = true
		input.Schedule = &schedule
		saved, err := repo.Views.UpdateView(ctx, viewFixtureActor(t, actor), project.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: input, Revision: current.SettingsRevision})
		return saved.Schedule, err
	}
	schedule, err := calendarEdit(editor, viewsmodel.ProjectViewScheduleSettings{Layout: "calendar", Calendar: &viewsmodel.ProjectViewCalendarSettings{StartFieldID: "due"}})
	must(t, err)
	if schedule.Layout != "calendar" || schedule.Calendar == nil || schedule.Calendar.StartFieldID != "due" {
		t.Fatalf("the layout and calendar dates were not saved: %+v", schedule)
	}
	_, err = calendarEdit(editor, viewsmodel.ProjectViewScheduleSettings{Calendar: &viewsmodel.ProjectViewCalendarSettings{StartFieldID: "private-due"}})
	requireDomainError(t, err, http.StatusForbidden, "project_view_criteria_forbidden")
	schedule, err = calendarEdit(admin, viewsmodel.ProjectViewScheduleSettings{Calendar: &viewsmodel.ProjectViewCalendarSettings{StartFieldID: "private-due"}})
	must(t, err)
	if schedule.Layout != "calendar" || schedule.Calendar.StartFieldID != "private-due" {
		t.Fatalf("an omitted layout did not keep the saved one: %+v", schedule)
	}
	visible, err = viewsReader.View(ctx, editor, project.ID, view.ID)
	must(t, err)
	if visible.Schedule.Layout != "calendar" || visible.Schedule.Calendar != nil || visible.Stale {
		t.Fatalf("the calendar shows a protected field: %+v", visible.Schedule)
	}
	_, err = calendarEdit(editor, viewsmodel.ProjectViewScheduleSettings{Calendar: &viewsmodel.ProjectViewCalendarSettings{StartFieldID: "due"}})
	requireDomainError(t, err, http.StatusForbidden, "project_view_criteria_forbidden")
	updated.ViewInput = visible.ViewInput
	updated.SettingsRevision = visible.SettingsRevision
	adminView, err = viewsReader.View(ctx, admin, project.ID, view.ID)
	must(t, err)

	adminEdit := adminView.ViewInput
	rootColumns, childColumns = []string{"__schedule", "private-b"}, []string{"private-b", "__schedule"}
	adminEdit.Schedule = &viewsmodel.ProjectViewScheduleSettings{Columns: &rootColumns,
		Levels: []viewsmodel.ProjectViewScheduleLevel{{Level: 2, Columns: &childColumns}}, NodeFilter: adminView.Schedule.NodeFilter, ShowTasks: true,
		Layout: "calendar", Calendar: adminView.Schedule.Calendar}
	_, err = repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: adminEdit, Revision: adminView.SettingsRevision, ReplaceCriteria: true})
	must(t, err)
	newVisible, err := viewsReader.View(ctx, editor, project.ID, view.ID)
	must(t, err)
	if updated.SettingsRevision != newVisible.SettingsRevision {
		t.Fatal("replacing only unreadable schedule columns changed the collaborator's settings revision")
	}
	edit = newVisible.ViewInput
	edit.Schedule.NodeFilter = &viewsmodel.ProjectViewScheduleNodeFilter{Statuses: []string{"completed"}}
	_, err = repo.Views.UpdateView(ctx, viewFixtureActor(t, editor), project.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: edit, Revision: newVisible.SettingsRevision})
	requireDomainError(t, err, http.StatusForbidden, "project_view_criteria_forbidden")

	adminView, err = viewsReader.View(ctx, admin, project.ID, view.ID)
	must(t, err)
	adminEdit = adminView.ViewInput
	adminEdit.CriteriaAudience = "project_administrators"
	adminEdit.Schedule.NodeFilter = &viewsmodel.ProjectViewScheduleNodeFilter{AssigneeIDs: []string{admin.MemberID}}
	adminView, err = repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, view.ID,
		viewsmodel.ProjectViewEditInput{ViewInput: adminEdit, Revision: adminView.SettingsRevision, ReplaceCriteria: true})
	must(t, err)
	adminsOnly, err := viewsReader.View(ctx, editor, project.ID, view.ID)
	must(t, err)
	if adminsOnly.CanQuery || adminsOnly.Schedule.NodeFilter != nil {
		t.Fatalf("admin-only schedule criteria were projected to a collaborator: %+v", adminsOnly)
	}
	adminEdit = adminView.ViewInput
	adminEdit.Schedule.NodeFilter = &viewsmodel.ProjectViewScheduleNodeFilter{AssigneeIDs: []string{editor.MemberID}}
	_, err = repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, view.ID,
		viewsmodel.ProjectViewEditInput{ViewInput: adminEdit, Revision: adminView.SettingsRevision, ReplaceCriteria: true})
	must(t, err)
	newVisible, err = viewsReader.View(ctx, editor, project.ID, view.ID)
	must(t, err)
	if newVisible.SettingsRevision != adminsOnly.SettingsRevision || newVisible.CanQuery || newVisible.Schedule.NodeFilter != nil {
		t.Fatal("changing an administrator-only schedule assignee affected the collaborator's metadata or settings revision")
	}
}

func TestProjectScheduleViewTemplateRoundTripOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	viewsReader := newTestViewsReader(t, db, repo)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "Scheduled template source"})
	must(t, err)
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, viewFixtureHierarchyDefinition())
	must(t, err)
	ordinary, schedule := []string{"__assignees"}, []string{"__schedule"}
	input := viewsmodel.ViewInput{Name: "Release window", TypeID: "issue", Visibility: "shared", Mode: "list", Columns: &ordinary,
		Schedule: &viewsmodel.ProjectViewScheduleSettings{Columns: &schedule, ShowDependencies: true}}
	_, err = repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, input)
	must(t, err)
	input.Name = "Named member window"
	input.Schedule = &viewsmodel.ProjectViewScheduleSettings{Columns: &schedule, NodeFilter: &viewsmodel.ProjectViewScheduleNodeFilter{AssigneeIDs: []string{admin.MemberID}}}
	_, err = repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, input)
	must(t, err)
	preview, err := repo.Definition.PreviewProjectTemplateCapture(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	if len(preview.SharedViews) != 1 || preview.SharedViews[0].Name != "Release window" {
		t.Fatalf("template exported a nonportable assignee filter or lost the scheduled view: %+v", preview.SharedViews)
	}
	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForAPITest(t, admin), configmodel.CreateTemplateInput{ProjectID: project.ID, Name: "Scheduled template"})
	must(t, err)
	derived, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "Scheduled project", SpaceID: project.SpaceID, TemplateID: template.ID})
	must(t, err)
	views, err := viewsReader.Views(ctx, admin, derived.ID)
	must(t, err)
	if len(views) != 1 || views[0].Schedule == nil || !views[0].Schedule.ShowDependencies ||
		!slices.Equal(*views[0].Schedule.Columns, schedule) || !slices.Equal(*views[0].Columns, ordinary) {
		t.Fatalf("scheduled settings were lost or merged into ordinary columns when creating from template: %+v", views)
	}
}
