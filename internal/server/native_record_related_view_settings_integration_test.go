package server_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestRecordRelatedViewSettingsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	creator := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	collaborator := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "实例关联视图设置")
	must(t, err)
	newView := func(id string, rule *configmodel.ProjectRelatedViewCollaborators) configmodel.ProjectDetailRelatedView {
		return configmodel.ProjectDetailRelatedView{ID: id, Name: id, Collaborators: rule,
			Sources: []configmodel.ProjectDetailRelatedViewSource{{ID: "all", Name: "交付", TypeID: "delivery"}},
			Columns: []configmodel.ProjectRelatedViewColumn{
				{Kind: "title"},
				{Kind: "field", ID: "secret", Name: "内部备注", FieldKind: "text",
					Mappings: []configmodel.ProjectRelatedViewColumnMapping{{SourceID: "all", FieldID: "private-note"}}},
			},
		}
	}
	const sharedView, secretOperand = "shared-view", "private-saved-operand"
	shared := newView(sharedView, &configmodel.ProjectRelatedViewCollaborators{AnyMember: true})
	shared.DefaultOperations = &workitemfixture.RecordRelatedViewOperations{
		Filter:       &viewsmodel.RecordQueryFilter{FieldID: "title", Operator: "contains", Value: json.RawMessage(`"ready"`)},
		SortColumnID: "title",
	}
	viewList := []configmodel.ProjectDetailRelatedView{
		shared,
		newView("creator-view", &configmodel.ProjectRelatedViewCollaborators{Creator: true}),
		newView("role-view", &configmodel.ProjectRelatedViewCollaborators{RoleIDs: []string{"reviewer"}}),
		newView("admin-view", &configmodel.ProjectRelatedViewCollaborators{}),
		newView("disabled-view", nil),
	}
	release := publishViewFixtureTemplate(t, repo, admin, space.ID, configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "anchor", Key: "anchor", Name: "锚点", DetailFormID: "detail", RoleIDs: []string{"reviewer"}},
			{ID: "delivery", Key: "delivery", Name: "交付", RoleIDs: []string{"reviewer"},
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "private-note", ReadRoleIDs: []string{"reviewer"}}}},
		},
		Roles:  []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "审核人"}},
		Fields: []configmodel.ProjectField{{ID: "private-note", Key: "private-note", Name: "内部备注", Kind: "text"}},
		Forms: []configmodel.ProjectForm{{ID: "detail", Key: "detail", Name: "详情", Context: "detail", TypeID: "anchor",
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "details", Name: "详情", RelatedViews: viewList}}}}},
	})
	project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "实际工作项", SpaceID: space.ID}, release)
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, creator.MemberID, "admin")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, collaborator.MemberID, "viewer")
	must(t, err)
	anchor, err := createAPITestRecord(t, repo.WorkItems, ctx, creator, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "anchor", Title: "发布总览", RoleAssignments: map[string][]string{"reviewer": {collaborator.MemberID}},
	}, "")
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, creator.MemberID, "viewer")
	must(t, err)
	first, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "A ready"}, "")
	must(t, err)
	second, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "B ready"}, "")
	must(t, err)
	pending, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "delivery", Title: "C pending",
		Values: map[string]json.RawMessage{"private-note": json.RawMessage(`"` + secretOperand + `"`)},
	}, "")
	must(t, err)
	get := func(actor testworld.Actor, viewID string) workitemfixture.RecordRelatedViewSettings {
		t.Helper()
		state, err := repo.Views.GetRecordRelatedViewSettings(ctx, viewFixtureActor(t, actor), project.ID, anchor.ID, viewID)
		must(t, err)
		return state
	}
	initial := get(creator, sharedView)
	if initial.ViewID != sharedView || initial.FormID != "detail" || initial.ConfigRevision < 1 ||
		initial.Revision != 0 || !initial.CanEdit || initial.HasOverride || initial.Operations != nil {
		t.Fatalf("wrong initial settings: %+v", initial)
	}
	for _, item := range []struct {
		who  testworld.Actor
		view string
		edit bool
	}{
		{creator, "creator-view", true}, {collaborator, "creator-view", false},
		{creator, "role-view", false}, {collaborator, "role-view", true},
		{creator, "admin-view", false}, {admin, "admin-view", true}, {admin, "disabled-view", false},
	} {
		if got := get(item.who, item.view); got.CanEdit != item.edit {
			t.Fatalf("incorrect settings collaborator grant for %s on %s: %+v", item.who.MemberID, item.view, got)
		}
	}
	input := viewsmodel.RecordRelatedViewSettingsInput{ExpectedConfigRevision: initial.ConfigRevision, ExpectedFormID: initial.FormID}
	update := func(actor testworld.Actor, revision int64, operations *workitemfixture.RecordRelatedViewOperations) workitemfixture.RecordRelatedViewSettings {
		t.Helper()
		next := input
		next.ExpectedRevision, next.Operations, next.ResetToDefaults = revision, operations, operations == nil
		state, err := repo.Views.PutRecordRelatedViewSettings(ctx, viewFixtureActor(t, actor), project.ID, anchor.ID, sharedView, next)
		must(t, err)
		return state
	}
	bad := input
	bad.Operations = &workitemfixture.RecordRelatedViewOperations{}
	_, err = repo.Views.PutRecordRelatedViewSettings(ctx, viewFixtureActor(t, admin), project.ID, anchor.ID, "disabled-view", bad)
	requireDomainError(t, err, http.StatusForbidden, "related_view_settings_forbidden")
	bad.ExpectedFormID = "wrong-form"
	_, err = repo.Views.PutRecordRelatedViewSettings(ctx, viewFixtureActor(t, creator), project.ID, anchor.ID, sharedView, bad)
	requireDomainError(t, err, http.StatusConflict, "stale_related_view_settings")
	bad.ExpectedFormID = initial.FormID
	bad.ResetToDefaults = true
	_, err = repo.Views.PutRecordRelatedViewSettings(ctx, viewFixtureActor(t, creator), project.ID, anchor.ID, sharedView, bad)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_related_view_settings")

	read := func(actor testworld.Actor, cursor string, limit int) workitemfixture.RecordRelatedViewPage {
		t.Helper()
		page, err := repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, actor), project.ID, anchor.ID, sharedView, workitemmodel.RecordPageQuery{Cursor: cursor, Limit: limit})
		must(t, err)
		return page
	}
	assertIDs := func(page workitemfixture.RecordRelatedViewPage, expected ...string) {
		t.Helper()
		ids := make([]string, 0, len(page.Items))
		for _, item := range page.Items {
			ids = append(ids, item.RecordID)
		}
		if !slices.Equal(ids, expected) {
			t.Fatalf("wrong view order/selection: %+v; expected %v", page, expected)
		}
	}
	before := read(creator, "", 1)
	assertIDs(before, first.ID)
	if !before.DefaultsApplied || before.SettingsApplied || before.NextCursor == "" {
		t.Fatalf("authored defaults did not load initially: %+v", before)
	}
	saved := update(creator, 0, &workitemfixture.RecordRelatedViewOperations{SortColumnID: "title", SortDirection: "desc"})
	if !saved.HasOverride || saved.Revision != 1 || saved.Operations == nil || saved.Operations.SortDirection != "desc" {
		t.Fatalf("viewer could not persist allowed operations: %+v", saved)
	}
	_, err = repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, creator), project.ID, anchor.ID, sharedView, workitemmodel.RecordPageQuery{Cursor: before.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	savedHead := read(collaborator, "", 1)
	assertIDs(savedHead, pending.ID)
	if savedHead.DefaultsApplied || !savedHead.SettingsApplied || savedHead.SettingsRevision != saved.Revision || savedHead.NextCursor == "" {
		t.Fatalf("saved operations did not take precedence: %+v", savedHead)
	}
	assertIDs(read(collaborator, savedHead.NextCursor, 20), second.ID, first.ID)
	explicit, err := repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, creator), project.ID, anchor.ID, sharedView, workitemfixture.RecordRelatedViewQuery{SortColumnID: "title"})
	must(t, err)
	assertIDs(explicit, first.ID, second.ID, pending.ID)
	if explicit.DefaultsApplied || explicit.SettingsApplied || explicit.SettingsRevision != 0 {
		t.Fatalf("explicit operations inherited settings: %+v", explicit)
	}
	_, err = repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, collaborator), project.ID, anchor.ID, sharedView, workitemfixture.RecordRelatedViewQuery{
		RecordPageQuery: workitemmodel.RecordPageQuery{Cursor: savedHead.NextCursor}, SkipViewDefaults: true,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	skip, err := repo.WorkItems.QueryRecordRelatedView(ctx, workItemActorForAPITest(t, creator), project.ID, anchor.ID, sharedView, workitemfixture.RecordRelatedViewQuery{SkipViewDefaults: true})
	must(t, err)
	assertIDs(skip, pending.ID, second.ID, first.ID)

	empty := update(collaborator, saved.Revision, &workitemfixture.RecordRelatedViewOperations{})
	plain := read(collaborator, "", 1)
	assertIDs(plain, pending.ID)
	if plain.DefaultsApplied || !plain.SettingsApplied || plain.SettingsRevision != empty.Revision || empty.Operations == nil {
		t.Fatalf("empty override did not suppress authored defaults: %+v %+v", empty, plain)
	}
	_, err = repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, collaborator), project.ID, anchor.ID, sharedView, workitemmodel.RecordPageQuery{Cursor: savedHead.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	reset := update(creator, empty.Revision, nil)
	if reset.HasOverride || reset.Operations != nil || reset.Revision != 3 {
		t.Fatalf("reset failed to persist revisioned tombstone: %+v", reset)
	}
	_, err = repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, collaborator), project.ID, anchor.ID, sharedView, workitemmodel.RecordPageQuery{Cursor: plain.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	resetPage := read(creator, "", 20)
	assertIDs(resetPage, first.ID, second.ID)
	if !resetPage.DefaultsApplied || resetPage.SettingsApplied || resetPage.SettingsRevision != 0 {
		t.Fatalf("tombstone did not restore defaults: %+v", resetPage)
	}

	private := &workitemfixture.RecordRelatedViewOperations{Filter: &viewsmodel.RecordQueryFilter{FieldID: "secret", Operator: "eq", Value: json.RawMessage(`"` + secretOperand + `"`)}}
	bad = input
	bad.ExpectedRevision, bad.Operations = reset.Revision, private
	_, err = repo.Views.PutRecordRelatedViewSettings(ctx, viewFixtureActor(t, creator), project.ID, anchor.ID, sharedView, bad)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_related_view_column")
	protected := update(admin, reset.Revision, private)
	memberRead := get(creator, sharedView)
	if !memberRead.CanEdit || !memberRead.HasOverride || memberRead.Operations != nil || memberRead.Revision != protected.Revision {
		t.Fatalf("editor was given unreadable saved operands: %+v", memberRead)
	}
	assertIDs(read(creator, "", 20))
	assertIDs(read(admin, "", 20), pending.ID)
	installation := installViewFixtureApp(t, repo, admin, project, "只读取实例视图的应用", "viewer", []string{openplatformbiz.ApplicationScopeWorkItemsRead})
	app := issueViewFixtureApp(t, repo, installation, nil)
	assertIDs(read(app, "", 20))
	_, err = repo.Views.GetRecordRelatedViewSettings(ctx, viewFixtureActor(t, app), project.ID, anchor.ID, sharedView)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	contest := input
	contest.ExpectedRevision, contest.Operations = protected.Revision, &workitemfixture.RecordRelatedViewOperations{}
	errors := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := repo.Views.PutRecordRelatedViewSettings(ctx, viewFixtureActor(t, creator), project.ID, anchor.ID, sharedView, contest)
			errors <- err
		}()
	}
	a, b := <-errors, <-errors
	if a != nil {
		a, b = b, a
	}
	must(t, a)
	requireDomainError(t, b, http.StatusConflict, "stale_related_view_settings")
	winner := get(creator, sharedView)
	if winner.Revision != protected.Revision+1 {
		t.Fatalf("concurrent writes did not serialize: %+v", winner)
	}
	var audited string
	must(t, db.QueryRowContext(ctx, `SELECT details::text FROM audit_events
		WHERE project_id=$1 AND resource_id=$2 AND event_type='work_item.related_view_settings_updated' AND resource_revision=$3`,
		project.ID, anchor.ID, protected.Revision).Scan(&audited))
	if strings.Contains(audited, secretOperand) || !strings.Contains(audited, sharedView) {
		t.Fatalf("unsafe or incomplete settings audit: %s", audited)
	}

	draft, err := viewFixtureCurrentDefinition(ctx, repo, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	draft.Forms[0].DetailLayout.Tabs[0].RelatedViews[0].DefaultOperations.SortDirection = "desc"
	revised := publishViewFixtureTemplate(t, repo, admin, space.ID, draft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, project.ID, revised)
	must(t, err)
	fresh := get(creator, sharedView)
	if fresh.ConfigRevision <= initial.ConfigRevision || fresh.Revision != 0 || fresh.HasOverride {
		t.Fatalf("configuration version inherited a different scope's settings: %+v", fresh)
	}
	_, err = repo.Views.PutRecordRelatedViewSettings(ctx, viewFixtureActor(t, creator), project.ID, anchor.ID, sharedView, contest)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
	assertIDs(read(creator, "", 20), second.ID, first.ID)
}
