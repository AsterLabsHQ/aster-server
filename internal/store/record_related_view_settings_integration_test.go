package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestRecordRelatedViewSettingsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	creator := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	collaborator := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "实例关联视图设置")
	must(t, err)
	newView := func(id string, rule *store.ProjectRelatedViewCollaborators) store.ProjectDetailRelatedView {
		return store.ProjectDetailRelatedView{ID: id, Name: id, Collaborators: rule,
			Sources: []store.ProjectDetailRelatedViewSource{{ID: "all", Name: "交付", TypeID: "delivery"}},
			Columns: []store.ProjectRelatedViewColumn{
				{Kind: "title"},
				{Kind: "field", ID: "secret", Name: "内部备注", FieldKind: "text",
					Mappings: []store.ProjectRelatedViewColumnMapping{{SourceID: "all", FieldID: "private-note"}}},
			},
		}
	}
	const sharedView, secretOperand = "shared-view", "private-saved-operand"
	shared := newView(sharedView, &store.ProjectRelatedViewCollaborators{AnyMember: true})
	shared.DefaultOperations = &workitemfixture.RecordRelatedViewOperations{
		Filter:       &store.RecordQueryFilter{FieldID: "title", Operator: "contains", Value: json.RawMessage(`"ready"`)},
		SortColumnID: "title",
	}
	viewList := []store.ProjectDetailRelatedView{
		shared,
		newView("creator-view", &store.ProjectRelatedViewCollaborators{Creator: true}),
		newView("role-view", &store.ProjectRelatedViewCollaborators{RoleIDs: []string{"reviewer"}}),
		newView("admin-view", &store.ProjectRelatedViewCollaborators{}),
		newView("disabled-view", nil),
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "anchor", Key: "anchor", Name: "锚点", DetailFormID: "detail", RoleIDs: []string{"reviewer"}},
			{ID: "delivery", Key: "delivery", Name: "交付", RoleIDs: []string{"reviewer"},
				FieldBindings: []store.ProjectFieldBinding{{FieldID: "private-note", ReadRoleIDs: []string{"reviewer"}}}},
		},
		Roles:  []store.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "审核人"}},
		Fields: []store.ProjectField{{ID: "private-note", Key: "private-note", Name: "内部备注", Kind: "text"}},
		Forms: []store.ProjectForm{{ID: "detail", Key: "detail", Name: "详情", Context: "detail", TypeID: "anchor",
			DetailLayout: &store.ProjectDetailLayout{Tabs: []store.ProjectDetailLayoutTab{{ID: "details", Name: "详情", RelatedViews: viewList}}}}},
	})
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "实际工作项", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, creator.MemberID, "admin")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, collaborator.MemberID, "viewer")
	must(t, err)
	anchor, err := createRecordForTest(repo, ctx, creator, project.ID, store.CreateRecordInput{
		TypeID: "anchor", Title: "发布总览", RoleAssignments: map[string][]string{"reviewer": {collaborator.MemberID}},
	}, "")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, creator.MemberID, "viewer")
	must(t, err)
	first, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "A ready"}, "")
	must(t, err)
	second, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "B ready"}, "")
	must(t, err)
	pending, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "delivery", Title: "C pending",
		Values: map[string]json.RawMessage{"private-note": json.RawMessage(`"` + secretOperand + `"`)},
	}, "")
	must(t, err)
	get := func(actor store.Principal, viewID string) workitemfixture.RecordRelatedViewSettings {
		t.Helper()
		state, err := viewsServiceForTest(repo).GetRecordRelatedViewSettings(ctx, viewsActorForTest(actor), project.ID, anchor.ID, viewID)
		must(t, err)
		return state
	}
	initial := get(creator, sharedView)
	if initial.ViewID != sharedView || initial.FormID != "detail" || initial.ConfigRevision < 1 ||
		initial.Revision != 0 || !initial.CanEdit || initial.HasOverride || initial.Operations != nil {
		t.Fatalf("wrong initial settings: %+v", initial)
	}
	for _, item := range []struct {
		who  store.Principal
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
	input := store.RecordRelatedViewSettingsInput{ExpectedConfigRevision: initial.ConfigRevision, ExpectedFormID: initial.FormID}
	update := func(actor store.Principal, revision int64, operations *workitemfixture.RecordRelatedViewOperations) workitemfixture.RecordRelatedViewSettings {
		t.Helper()
		next := input
		next.ExpectedRevision, next.Operations, next.ResetToDefaults = revision, operations, operations == nil
		state, err := viewsServiceForTest(repo).PutRecordRelatedViewSettings(ctx, viewsActorForTest(actor), project.ID, anchor.ID, sharedView, next)
		must(t, err)
		return state
	}
	bad := input
	bad.Operations = &workitemfixture.RecordRelatedViewOperations{}
	_, err = viewsServiceForTest(repo).PutRecordRelatedViewSettings(ctx, viewsActorForTest(admin), project.ID, anchor.ID, "disabled-view", bad)
	requireDomainError(t, err, http.StatusForbidden, "related_view_settings_forbidden")
	bad.ExpectedFormID = "wrong-form"
	_, err = viewsServiceForTest(repo).PutRecordRelatedViewSettings(ctx, viewsActorForTest(creator), project.ID, anchor.ID, sharedView, bad)
	requireDomainError(t, err, http.StatusConflict, "stale_related_view_settings")
	bad.ExpectedFormID = initial.FormID
	bad.ResetToDefaults = true
	_, err = viewsServiceForTest(repo).PutRecordRelatedViewSettings(ctx, viewsActorForTest(creator), project.ID, anchor.ID, sharedView, bad)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_related_view_settings")

	read := func(actor store.Principal, cursor string, limit int) workitemfixture.RecordRelatedViewPage {
		t.Helper()
		page, err := workItemServiceForTest(repo).ReadRecordRelatedView(ctx, workItemActorForTest(actor), project.ID, anchor.ID, sharedView, store.RecordPageQuery{Cursor: cursor, Limit: limit})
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
	_, err = workItemServiceForTest(repo).ReadRecordRelatedView(ctx, workItemActorForTest(creator), project.ID, anchor.ID, sharedView, store.RecordPageQuery{Cursor: before.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	savedHead := read(collaborator, "", 1)
	assertIDs(savedHead, pending.ID)
	if savedHead.DefaultsApplied || !savedHead.SettingsApplied || savedHead.SettingsRevision != saved.Revision || savedHead.NextCursor == "" {
		t.Fatalf("saved operations did not take precedence: %+v", savedHead)
	}
	assertIDs(read(collaborator, savedHead.NextCursor, 20), second.ID, first.ID)
	explicit, err := workItemServiceForTest(repo).QueryRecordRelatedView(ctx, workItemActorForTest(creator), project.ID, anchor.ID, sharedView, workitemfixture.RecordRelatedViewQuery{SortColumnID: "title"})
	must(t, err)
	assertIDs(explicit, first.ID, second.ID, pending.ID)
	if explicit.DefaultsApplied || explicit.SettingsApplied || explicit.SettingsRevision != 0 {
		t.Fatalf("explicit operations inherited settings: %+v", explicit)
	}
	_, err = workItemServiceForTest(repo).QueryRecordRelatedView(ctx, workItemActorForTest(collaborator), project.ID, anchor.ID, sharedView, workitemfixture.RecordRelatedViewQuery{
		RecordPageQuery: store.RecordPageQuery{Cursor: savedHead.NextCursor}, SkipViewDefaults: true,
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	skip, err := workItemServiceForTest(repo).QueryRecordRelatedView(ctx, workItemActorForTest(creator), project.ID, anchor.ID, sharedView, workitemfixture.RecordRelatedViewQuery{SkipViewDefaults: true})
	must(t, err)
	assertIDs(skip, pending.ID, second.ID, first.ID)

	empty := update(collaborator, saved.Revision, &workitemfixture.RecordRelatedViewOperations{})
	plain := read(collaborator, "", 1)
	assertIDs(plain, pending.ID)
	if plain.DefaultsApplied || !plain.SettingsApplied || plain.SettingsRevision != empty.Revision || empty.Operations == nil {
		t.Fatalf("empty override did not suppress authored defaults: %+v %+v", empty, plain)
	}
	_, err = workItemServiceForTest(repo).ReadRecordRelatedView(ctx, workItemActorForTest(collaborator), project.ID, anchor.ID, sharedView, store.RecordPageQuery{Cursor: savedHead.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	reset := update(creator, empty.Revision, nil)
	if reset.HasOverride || reset.Operations != nil || reset.Revision != 3 {
		t.Fatalf("reset failed to persist revisioned tombstone: %+v", reset)
	}
	_, err = workItemServiceForTest(repo).ReadRecordRelatedView(ctx, workItemActorForTest(collaborator), project.ID, anchor.ID, sharedView, store.RecordPageQuery{Cursor: plain.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	resetPage := read(creator, "", 20)
	assertIDs(resetPage, first.ID, second.ID)
	if !resetPage.DefaultsApplied || resetPage.SettingsApplied || resetPage.SettingsRevision != 0 {
		t.Fatalf("tombstone did not restore defaults: %+v", resetPage)
	}

	private := &workitemfixture.RecordRelatedViewOperations{Filter: &store.RecordQueryFilter{FieldID: "secret", Operator: "eq", Value: json.RawMessage(`"` + secretOperand + `"`)}}
	bad = input
	bad.ExpectedRevision, bad.Operations = reset.Revision, private
	_, err = viewsServiceForTest(repo).PutRecordRelatedViewSettings(ctx, viewsActorForTest(creator), project.ID, anchor.ID, sharedView, bad)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_related_view_column")
	protected := update(admin, reset.Revision, private)
	memberRead := get(creator, sharedView)
	if !memberRead.CanEdit || !memberRead.HasOverride || memberRead.Operations != nil || memberRead.Revision != protected.Revision {
		t.Fatalf("editor was given unreadable saved operands: %+v", memberRead)
	}
	assertIDs(read(creator, "", 20))
	assertIDs(read(admin, "", 20), pending.ID)
	installation := installLinkTestApplication(t, repo, admin, project, "只读取实例视图的应用", "viewer", []string{store.ApplicationScopeWorkItemsRead})
	app := issueEventTestPrincipal(t, repo, installation, nil)
	assertIDs(read(app, "", 20))
	_, err = viewsServiceForTest(repo).GetRecordRelatedViewSettings(ctx, viewsActorForTest(app), project.ID, anchor.ID, sharedView)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")

	contest := input
	contest.ExpectedRevision, contest.Operations = protected.Revision, &workitemfixture.RecordRelatedViewOperations{}
	errors := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := viewsServiceForTest(repo).PutRecordRelatedViewSettings(ctx, viewsActorForTest(creator), project.ID, anchor.ID, sharedView, contest)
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

	draft, err := definitionFixtureDraft(ctx, repo, admin, space.ID)
	must(t, err)
	draft.Forms[0].DetailLayout.Tabs[0].RelatedViews[0].DefaultOperations.SortDirection = "desc"
	revised := publishDefinitionFixture(t, repo, admin, space.ID, draft)
	_, err = publishDefinitionFixtureToProject(ctx, repo, admin, project.ID, initial.ConfigRevision, revised.Revision)
	must(t, err)
	fresh := get(creator, sharedView)
	if fresh.ConfigRevision <= initial.ConfigRevision || fresh.Revision != 0 || fresh.HasOverride {
		t.Fatalf("configuration version inherited a different scope's settings: %+v", fresh)
	}
	_, err = viewsServiceForTest(repo).PutRecordRelatedViewSettings(ctx, viewsActorForTest(creator), project.ID, anchor.ID, sharedView, contest)
	requireDomainError(t, err, http.StatusConflict, "stale_config_revision")
	assertIDs(read(creator, "", 20), second.ID, first.ID)
}
