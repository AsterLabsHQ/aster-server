package store_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
)

func TestProjectTreeViewSelectedPrefixStalesWithoutRewritingOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "Tree binding"})
	must(t, err)
	definition := hierarchyTreeDefinition()
	definition.Relations = append(definition.Relations, store.Relation{ID: "replacement", Name: "Replacement", ReverseName: "Parent",
		SourceTypeID: "issue", TargetTypeID: "issue", Hierarchy: true})
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)
	input := store.ViewInput{Name: "Bound tree", TypeID: "issue", Visibility: "shared", Mode: "tree",
		Tree: &store.ProjectTreeViewSettings{TreeID: "delivery", Depth: 2, RootSort: "created_asc",
			Levels: []store.ProjectTreeViewLevel{{Level: 2, Sort: "title_desc"}}}}
	view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, input)
	must(t, err)
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	config.Modules = []store.Module{{ID: "issues", Name: "Issues", TypeID: "issue", DefaultViewID: view.ID}}
	_, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(admin), project.ID, projectContent(config))
	must(t, err)
	readSettings := func() []byte {
		t.Helper()
		var jsonb []byte
		must(t, db.QueryRowContext(ctx, `SELECT settings FROM project_views WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, view.ID).Scan(&jsonb))
		return jsonb
	}
	originalSettings := readSettings()
	exported, err := definitionServiceForTest(repo).PreviewProjectTemplateCapture(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	if len(exported.SharedViews) != 1 || exported.SharedViews[0].Tree.TreeID != "delivery" {
		t.Fatalf("template capture omitted the selected tree settings: %+v", exported.SharedViews)
	}
	wire, err := json.Marshal(exported.SharedViews[0])
	must(t, err)
	if bytes.Contains(wire, []byte("treeBinding")) {
		t.Fatalf("template capture exposed a project-specific binding: %s", wire)
	}
	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(admin), store.CreateTemplateInput{ProjectID: project.ID, Name: "Tree template"})
	must(t, err)
	derived, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(admin), store.CreateProjectInput{Name: "Derived tree", SpaceID: project.SpaceID, TemplateID: template.ID})
	must(t, err)
	viewsReader := newTestViewsReader(t, db, repo)
	derivedViews, err := viewsReader.Views(ctx, admin, derived.ID)
	must(t, err)
	if len(derivedViews) != 1 || derivedViews[0].Tree.TreeID != "delivery" || derivedViews[0].Stale || !derivedViews[0].CanQuery {
		t.Fatalf("template instantiation did not bind the tree in its destination: %+v", derivedViews)
	}

	definition.HierarchyTrees[0].Name = "Renamed tree"
	definition.HierarchyTrees[0].Levels = definition.HierarchyTrees[0].Levels[:1]
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)
	current, err := viewsReader.View(ctx, admin, project.ID, view.ID)
	must(t, err)
	if current.Stale || current.SettingsRevision != view.SettingsRevision || !bytes.Equal(originalSettings, readSettings()) {
		t.Fatal("renaming or removing levels outside the selected prefix changed the saved view or its revision")
	}

	definition.HierarchyTrees[0].Levels[0].RelationID = "replacement"
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)
	stale, err := viewsReader.View(ctx, admin, project.ID, view.ID)
	must(t, err)
	config, err = definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	if !stale.Stale || stale.CanQuery || stale.SettingsRevision == current.SettingsRevision ||
		!bytes.Equal(originalSettings, readSettings()) || config.Modules[0].DefaultViewID != view.ID {
		t.Fatalf("a same-depth relation change rewrote the view or failed to make its existing binding stale: %+v", stale)
	}
	unchanged, err := viewsServiceForTest(repo).UpdateView(ctx, viewsActorForTest(admin), project.ID, view.ID, store.ProjectViewEditInput{ViewInput: input, Revision: stale.SettingsRevision})
	must(t, err)
	if !unchanged.Stale || !bytes.Equal(originalSettings, readSettings()) {
		t.Fatal("echoing the settings silently rebound a stale view")
	}
	fresh, err := viewsServiceForTest(repo).UpdateView(ctx, viewsActorForTest(admin), project.ID, view.ID,
		store.ProjectViewEditInput{ViewInput: input, Revision: stale.SettingsRevision, ReplaceCriteria: true})
	must(t, err)
	if fresh.Stale || !fresh.CanQuery || bytes.Equal(originalSettings, readSettings()) {
		t.Fatalf("explicit replacement did not rebind the saved tree: %+v", fresh)
	}
}

func TestScopedProjectTreeViewEditsPreserveProtectedLayerSettingsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	viewsReader := newTestViewsReader(t, db, repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "Tree settings permissions"})
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	definition := hierarchyTreeDefinition()
	definition.Roles = []store.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "Reviewer"}}
	definition.Fields = []store.ProjectField{
		{ID: "public-note", Key: "public-note", Name: "Public note", Kind: "text"},
		{ID: "private-note", Key: "private-note", Name: "Private note", Kind: "text"},
	}
	definition.Types[0].RoleIDs = []string{"reviewer"}
	definition.Types[0].FieldBindings = []store.ProjectFieldBinding{
		{FieldID: "public-note"}, {FieldID: "private-note", ReadRoleIDs: []string{"reviewer"}},
	}
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)
	columns := []string{"public-note", "private-note"}
	input := store.ViewInput{Name: "Protected layers", TypeID: "issue", Visibility: "shared", Mode: "tree",
		Tree: &store.ProjectTreeViewSettings{TreeID: "delivery", Depth: 2, Levels: []store.ProjectTreeViewLevel{{Level: 2, Columns: &columns,
			Filter: &store.RecordQueryFilter{FieldID: "private-note", Operator: "eq", Value: json.RawMessage(`"restricted"`)}}}},
		Access: &store.ViewAccessSettings{Mode: "restricted", Grants: []store.ViewAccessGrant{{MemberID: editor.MemberID, Role: "collaborator"}}},
	}
	_, err = viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, input)
	requireDomainError(t, err, http.StatusBadRequest, "project_view_criteria_audience_conflict")
	input.CriteriaAudience = "project_administrators"
	view, err := viewsServiceForTest(repo).CreateView(ctx, viewsActorForTest(admin), project.ID, input)
	must(t, err)
	visible, err := viewsReader.View(ctx, editor, project.ID, view.ID)
	must(t, err)
	level := visible.Tree.Levels[0]
	if !visible.CanEdit || visible.CanQuery || level.Filter != nil || level.Columns == nil || !slices.Equal(*level.Columns, []string{"public-note"}) {
		t.Fatalf("collaborator received protected child-layer settings: %+v", visible)
	}
	edit := visible.ViewInput
	edit.Name = "Renamed by collaborator"
	edit.Tree = nil
	updated, err := viewsServiceForTest(repo).UpdateView(ctx, viewsActorForTest(editor), project.ID, view.ID,
		store.ProjectViewEditInput{ViewInput: edit, Revision: visible.SettingsRevision})
	must(t, err)
	edit = updated.ViewInput
	replacement := []string{"__status"}
	edit.Tree.Levels[0].Columns = &replacement
	_, err = viewsServiceForTest(repo).UpdateView(ctx, viewsActorForTest(editor), project.ID, view.ID,
		store.ProjectViewEditInput{ViewInput: edit, Revision: updated.SettingsRevision})
	must(t, err)
	full, err := viewsReader.View(ctx, admin, project.ID, view.ID)
	must(t, err)
	level = full.Tree.Levels[0]
	if full.Name != "Renamed by collaborator" || level.Filter == nil || level.Filter.FieldID != "private-note" ||
		level.Columns == nil || !slices.Equal(*level.Columns, []string{"__status", "private-note"}) {
		t.Fatalf("scoped edits replaced protected child-layer settings: %+v", full)
	}
}
