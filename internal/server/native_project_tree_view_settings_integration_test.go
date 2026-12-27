package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestProjectTreeViewSelectedPrefixStalesWithoutRewritingOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "Tree binding"})
	must(t, err)
	definition := viewFixtureHierarchyDefinition()
	definition.Relations = append(definition.Relations, configmodel.Relation{ID: "replacement", Name: "Replacement", ReverseName: "Parent",
		SourceTypeID: "issue", TargetTypeID: "issue", Hierarchy: true})
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	input := viewsmodel.ViewInput{Name: "Bound tree", TypeID: "issue", Visibility: "shared", Mode: "tree",
		Tree: &viewsmodel.ProjectTreeViewSettings{TreeID: "delivery", Depth: 2, RootSort: "created_asc",
			Levels: []viewsmodel.ProjectTreeViewLevel{{Level: 2, Sort: "title_desc"}}}}
	view, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, input)
	must(t, err)
	config, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	config.Modules = []configmodel.Module{{ID: "issues", Name: "Issues", TypeID: "issue", DefaultViewID: view.ID}}
	_, err = repo.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), project.ID, projectContent(config))
	must(t, err)
	readSettings := func() []byte {
		t.Helper()
		var jsonb []byte
		must(t, db.QueryRowContext(ctx, `SELECT settings FROM project_views WHERE (tenant_id,project_id,id)=($1,$2,$3)`, admin.TenantID, project.ID, view.ID).Scan(&jsonb))
		return jsonb
	}
	originalSettings := readSettings()
	exported, err := repo.Definition.PreviewProjectTemplateCapture(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	if len(exported.SharedViews) != 1 || exported.SharedViews[0].Tree.TreeID != "delivery" {
		t.Fatalf("template capture omitted the selected tree settings: %+v", exported.SharedViews)
	}
	wire, err := json.Marshal(exported.SharedViews[0])
	must(t, err)
	if bytes.Contains(wire, []byte("treeBinding")) {
		t.Fatalf("template capture exposed a project-specific binding: %s", wire)
	}
	template, err := projectfixture.CaptureTemplate(ctx, repo.Definition, definitionActorForAPITest(t, admin), configmodel.CreateTemplateInput{ProjectID: project.ID, Name: "Tree template"})
	must(t, err)
	derived, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: "Derived tree", SpaceID: project.SpaceID, TemplateID: template.ID})
	must(t, err)
	viewsReader := newTestViewsReader(t, db, repo)
	derivedViews, err := viewsReader.Views(ctx, admin, derived.ID)
	must(t, err)
	if len(derivedViews) != 1 || derivedViews[0].Tree.TreeID != "delivery" || derivedViews[0].Stale || !derivedViews[0].CanQuery {
		t.Fatalf("template instantiation did not bind the tree in its destination: %+v", derivedViews)
	}

	definition.HierarchyTrees[0].Name = "Renamed tree"
	definition.HierarchyTrees[0].Levels = definition.HierarchyTrees[0].Levels[:1]
	owner := definitionActorForAPITest(t, admin)
	activeConfig, err := repo.Definition.Config(ctx, owner, project.ID)
	must(t, err)
	currentDraft, err := repo.Definition.ProjectDefinitionDraft(ctx, owner, project.ID)
	must(t, err)
	draft, err := repo.Definition.SaveProjectDefinitionDraft(ctx, owner, project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: currentDraft.Revision, BaseProjectRevision: activeConfig.Revision, Configuration: definition,
	})
	must(t, err)
	_, err = repo.Definition.PublishProjectDefinitionDraft(ctx, owner, project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	must(t, err)
	current, err := viewsReader.View(ctx, admin, project.ID, view.ID)
	must(t, err)
	if current.Stale || current.SettingsRevision != view.SettingsRevision || !bytes.Equal(originalSettings, readSettings()) {
		t.Fatal("renaming or removing levels outside the selected prefix changed the saved view or its revision")
	}

	definition.HierarchyTrees[0].Levels[0].RelationID = "replacement"
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	stale, err := viewsReader.View(ctx, admin, project.ID, view.ID)
	must(t, err)
	config, err = repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
	must(t, err)
	if !stale.Stale || stale.CanQuery || stale.SettingsRevision == current.SettingsRevision ||
		!bytes.Equal(originalSettings, readSettings()) || config.Modules[0].DefaultViewID != view.ID {
		t.Fatalf("a same-depth relation change rewrote the view or failed to make its existing binding stale: %+v", stale)
	}
	unchanged, err := repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, view.ID, viewsmodel.ProjectViewEditInput{ViewInput: input, Revision: stale.SettingsRevision})
	must(t, err)
	if !unchanged.Stale || !bytes.Equal(originalSettings, readSettings()) {
		t.Fatal("echoing the settings silently rebound a stale view")
	}
	fresh, err := repo.Views.UpdateView(ctx, viewFixtureActor(t, admin), project.ID, view.ID,
		viewsmodel.ProjectViewEditInput{ViewInput: input, Revision: stale.SettingsRevision, ReplaceCriteria: true})
	must(t, err)
	if fresh.Stale || !fresh.CanQuery || bytes.Equal(originalSettings, readSettings()) {
		t.Fatalf("explicit replacement did not rebind the saved tree: %+v", fresh)
	}
}

func TestScopedProjectTreeViewEditsPreserveProtectedLayerSettingsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	viewsReader := newTestViewsReader(t, db, repo)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	project, err := viewFixtureProject(t, repo, ctx, admin, configmodel.CreateProjectInput{Name: "Tree settings permissions"})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	definition := viewFixtureHierarchyDefinition()
	definition.Roles = []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "Reviewer"}}
	definition.Fields = []configmodel.ProjectField{
		{ID: "public-note", Key: "public-note", Name: "Public note", Kind: "text"},
		{ID: "private-note", Key: "private-note", Name: "Private note", Kind: "text"},
	}
	definition.Types[0].RoleIDs = []string{"reviewer"}
	definition.Types[0].FieldBindings = []configmodel.ProjectFieldBinding{
		{FieldID: "public-note"}, {FieldID: "private-note", ReadRoleIDs: []string{"reviewer"}},
	}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	columns := []string{"public-note", "private-note"}
	input := viewsmodel.ViewInput{Name: "Protected layers", TypeID: "issue", Visibility: "shared", Mode: "tree",
		Tree: &viewsmodel.ProjectTreeViewSettings{TreeID: "delivery", Depth: 2, Levels: []viewsmodel.ProjectTreeViewLevel{{Level: 2, Columns: &columns,
			Filter: &viewsmodel.RecordQueryFilter{FieldID: "private-note", Operator: "eq", Value: json.RawMessage(`"restricted"`)}}}},
		Access: &viewsmodel.ViewAccessSettings{Mode: "restricted", Grants: []viewsmodel.ViewAccessGrant{{MemberID: editor.MemberID, Role: "collaborator"}}},
	}
	_, err = repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, input)
	requireDomainError(t, err, http.StatusBadRequest, "project_view_criteria_audience_conflict")
	input.CriteriaAudience = "project_administrators"
	view, err := repo.Views.CreateView(ctx, viewFixtureActor(t, admin), project.ID, input)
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
	updated, err := repo.Views.UpdateView(ctx, viewFixtureActor(t, editor), project.ID, view.ID,
		viewsmodel.ProjectViewEditInput{ViewInput: edit, Revision: visible.SettingsRevision})
	must(t, err)
	edit = updated.ViewInput
	replacement := []string{"__status"}
	edit.Tree.Levels[0].Columns = &replacement
	_, err = repo.Views.UpdateView(ctx, viewFixtureActor(t, editor), project.ID, view.ID,
		viewsmodel.ProjectViewEditInput{ViewInput: edit, Revision: updated.SettingsRevision})
	must(t, err)
	full, err := viewsReader.View(ctx, admin, project.ID, view.ID)
	must(t, err)
	level = full.Tree.Levels[0]
	if full.Name != "Renamed by collaborator" || level.Filter == nil || level.Filter.FieldID != "private-note" ||
		level.Columns == nil || !slices.Equal(*level.Columns, []string{"__status", "private-note"}) {
		t.Fatalf("scoped edits replaced protected child-layer settings: %+v", full)
	}
}
