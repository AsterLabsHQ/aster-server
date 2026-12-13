package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/definitionfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestSpacePermissionGroupUsageOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	spaceAdmin := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	projectAdmin := testworld.Actor{TenantID: owner.TenantID, MemberID: "zhou"}
	ordinary := testworld.Actor{TenantID: owner.TenantID, MemberID: "lin"}
	foreign := otherTenantAdmin(t, db)
	space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "权限组来源")
	must(t, err)
	sibling, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, owner), "邻接空间")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), space.ID, spaceAdmin.MemberID, "admin")
	must(t, err)
	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), space.ID, ordinary.MemberID, "member")
	must(t, err)
	group, err := repo.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, owner), space.ID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "采购组", MemberIDs: []string{ordinary.MemberID},
	})
	must(t, err)
	alternate, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, owner), owner.RequestID, identityfixture.CreateTenantPermissionGroupInput{
		Name: "映射到全局组", MemberIDs: []string{ordinary.MemberID},
	})
	must(t, err)
	foreignGroup, err := repo.Definition.CreateSpaceUserGroup(ctx, definitionActorForAPITest(t, owner), sibling.ID, identityfixture.CreateTenantPermissionGroupInput{Name: "相邻空间组"})
	must(t, err)

	const privatePolicyValue = "hidden-condition-payload-marker"
	makeDefinition := func(typeName string) configmodel.ProjectDefinition {
		return configmodel.ProjectDefinition{Revision: 1,
			Fields: []configmodel.ProjectField{
				{ID: "report", Key: "report", Name: "报价记录", Kind: "text"},
				{ID: "classification", Key: "classification", Name: "业务分类", Kind: "text"},
			},
			Types: []configmodel.ProjectWorkItemType{{ID: "order", Key: "order", Name: typeName, ReadGroupIDs: []string{group.ID},
				FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "report", ReadGroupIDs: []string{group.ID}, WriteGroupIDs: []string{group.ID}}, {FieldID: "classification"}},
				VisibilityRules: []configmodel.WorkItemVisibilityRule{{ID: "restricted-orders", Name: "限制订单可见性", Match: "all", GroupIDs: []string{group.ID},
					Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "classification", Operator: "equals", Value: json.RawMessage(`"` + privatePolicyValue + `"`)}},
				}},
				ActionPolicy: &configmodel.WorkItemActionPolicy{
					Create: &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}},
					Export: &configmodel.WorkItemActionRule{GroupIDs: []string{group.ID}},
				},
			}},
		}
	}
	shared := makeDefinition("共享发布的订单")
	published := publishAPITestTemplate(t, repo, owner, space.ID, shared)

	createProject := func(name string, mappings map[string]string) definitionmodel.Project {
		t.Helper()
		input := configmodel.CreateProjectInput{Name: name, SpaceID: space.ID, TemplateID: published.ID, TemplateRevision: published.Revision}
		input.GroupMappings = mappings
		preview, err := repo.Definition.PreviewProjectCreation(ctx, definitionActorForAPITest(t, owner), input)
		must(t, err)
		if !preview.CanCreate {
			t.Fatalf("project fixture cannot be created: %+v", preview)
		}
		input.PreviewHash = preview.PreviewHash
		project, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, owner), input)
		must(t, err)
		return project
	}
	owned := createProject("可管理的本地定义项目", nil)
	hidden := createProject("hidden-project-name-marker", nil)
	mapped := createProject("已映射权限组的项目", map[string]string{group.ID: alternate.ID})
	empty, err := repo.Definition.CreateProject(ctx, definitionActorForAPITest(t, owner), configmodel.CreateProjectInput{Name: "空白项目", SpaceID: space.ID})
	must(t, err)
	for _, project := range []definitionmodel.Project{owned, mapped, empty} {
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, spaceAdmin.MemberID, "admin")
		must(t, err)
	}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), owned.ID, projectAdmin.MemberID, "admin")
	must(t, err)

	projectDraft, err := repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, owner), owned.ID)
	must(t, err)
	projectDraft, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForAPITest(t, owner), owned.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: projectDraft.Revision, BaseProjectRevision: projectDraft.BaseProjectRevision,
		Configuration: makeDefinition("项目现用的自有订单定义"),
	})
	must(t, err)
	projectCurrent, err := repo.Definition.PublishProjectDefinitionDraft(ctx, definitionActorForAPITest(t, owner), owned.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: projectDraft.Revision, BaseProjectRevision: projectDraft.BaseProjectRevision,
	})
	must(t, err)
	projectCurrent.Modules = []configmodel.Module{{ID: "orders", TypeID: "order", Name: "订单入口", VisibleGroupIDs: []string{group.ID}}}
	projectCurrent, err = repo.Definition.PublishConfig(ctx, definitionActorForAPITest(t, owner), owned.ID, projectContent(projectCurrent))
	must(t, err)
	projectDraft, err = repo.Definition.ProjectDefinitionDraft(ctx, definitionActorForAPITest(t, owner), owned.ID)
	must(t, err)
	projectDraft, err = repo.Definition.SaveProjectDefinitionDraft(ctx, definitionActorForAPITest(t, owner), owned.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: projectDraft.Revision, BaseProjectRevision: projectCurrent.Revision,
		Configuration: makeDefinition("项目草稿中的订单定义"),
	})
	must(t, err)

	template, err := repo.Definition.CreateTemplate(ctx, definitionActorForAPITest(t, owner), configmodel.CreateTemplateInput{
		Name: "空间模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	templateDefinition := makeDefinition("模板发布的订单")
	modules := []configmodel.Module{{ID: "template-orders", TypeID: "order", Name: "模板订单入口", VisibleGroupIDs: []string{group.ID}}}
	templateDraft, err := repo.Definition.SaveTemplateDraft(ctx, definitionActorForAPITest(t, owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &templateDefinition, Modules: &modules,
	})
	must(t, err)
	templateRelease, err := repo.Definition.PublishTemplateDraft(ctx, definitionActorForAPITest(t, owner), template.ID, configmodel.PublishProjectTemplateDraftInput{DraftRevision: templateDraft.DraftRevision})
	must(t, err)
	templateDefinition.Types[0].Name = "模板草稿中的订单"
	templateDraft, err = repo.Definition.SaveTemplateDraft(ctx, definitionActorForAPITest(t, owner), template.ID, configmodel.SaveProjectTemplateDraftInput{
		DraftRevision: templateDraft.DraftRevision, Name: "待发布模板名称", Definition: &templateDefinition,
	})
	must(t, err)

	list := func(actor testworld.Actor, groupID string, query definitionfixture.PermissionGroupUsageQuery) definitionfixture.PermissionGroupUsagePage {
		t.Helper()
		page, err := repo.Definition.SpacePermissionGroupUsage(ctx, definitionActorForAPITest(t, actor), space.ID, groupID, query)
		must(t, err)
		return page
	}
	query := definitionfixture.PermissionGroupUsageQuery{Limit: 1}
	first := list(spaceAdmin, group.ID, query)
	if first.GroupID != group.ID || !first.Active || first.NextCursor == "" || len(first.Items) != 1 {
		t.Fatalf("expected the first authorized source and cursor: %+v", first)
	}
	for _, check := range []struct {
		actor testworld.Actor
		group string
		kind  string
	}{{owner, group.ID, ""}, {spaceAdmin, alternate.ID, ""}, {spaceAdmin, group.ID, "template"}} {
		_, err := repo.Definition.SpacePermissionGroupUsage(ctx, definitionActorForAPITest(t, check.actor), space.ID, check.group,
			definitionfixture.PermissionGroupUsageQuery{Cursor: first.NextCursor, SourceKind: check.kind})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	}
	query.Cursor = first.NextCursor
	sources := slices.Clone(first.Items)
	sawEmptyContinuation := false
	for i := 0; query.Cursor != ""; i++ {
		if i >= 12 {
			t.Fatal("source cursor did not terminate")
		}
		page := list(spaceAdmin, group.ID, query)
		if len(page.Items) > 1 || page.NextCursor == query.Cursor {
			t.Fatalf("source scan exceeded its bound or repeated a cursor: %+v", page)
		}
		sawEmptyContinuation = sawEmptyContinuation || (len(page.Items) == 0 && page.NextCursor != "")
		sources = append(sources, page.Items...)
		query.Cursor = page.NextCursor
	}
	// The projects were created from a space template carrying the shared definition.
	sharedTemplate := published
	sharedDraft, err := repo.Definition.TemplateDraft(ctx, definitionActorForAPITest(t, owner), sharedTemplate.ID)
	must(t, err)
	if len(sources) != 6 || !sawEmptyContinuation {
		t.Fatalf("expected six distinct authorized matching versions and a bounded unmatched scan: %+v", sources)
	}
	expected := []struct {
		kind, id, state, typeName string
		revision                  int64
		module                    bool
	}{
		{"template", sharedTemplate.ID, "draft", "共享发布的订单", sharedDraft.DraftRevision, false},
		{"template", sharedTemplate.ID, "published", "共享发布的订单", sharedTemplate.Revision, false},
		{"project", owned.ID, "current", "项目现用的自有订单定义", projectCurrent.Revision, true},
		{"project", owned.ID, "draft", "项目草稿中的订单定义", projectDraft.Revision, false},
		{"template", template.ID, "draft", "模板草稿中的订单", templateDraft.DraftRevision, true},
		{"template", template.ID, "published", "模板发布的订单", templateRelease.Revision, true},
	}
	for _, target := range expected {
		i := slices.IndexFunc(sources, func(source definitionfixture.PermissionGroupUsageSource) bool {
			return source.Kind == target.kind && source.ID == target.id && source.State == target.state
		})
		if i < 0 || sources[i].Revision != target.revision {
			t.Fatalf("missing source version %+v in %+v", target, sources)
		}
		refs := sources[i].References
		want := []string{"type_read", "conditional_row_visibility", "field_read", "field_write", "create", "export"}
		if target.module {
			want = append(want, "module_visibility")
		}
		var actual []string
		for _, ref := range refs {
			if ref.TypeID != "order" || ref.TypeName != target.typeName || ref.TargetID == "" || ref.TargetName == "" {
				t.Fatalf("reference lost its exact configured location: %+v", ref)
			}
			actual = append(actual, ref.Permission)
		}
		slices.Sort(actual)
		slices.Sort(want)
		if !slices.Equal(actual, want) {
			t.Fatalf("incorrect permissions for %+v: %+v", target, refs)
		}
	}
	raw, err := json.Marshal(sources)
	must(t, err)
	for _, secret := range []string{privatePolicyValue, hidden.ID, hidden.Name, "conditions", "memberIds"} {
		if strings.Contains(string(raw), secret) {
			t.Fatalf("usage projection exposed %q: %s", secret, raw)
		}
	}
	alternateUsage := list(spaceAdmin, alternate.ID, definitionfixture.PermissionGroupUsageQuery{SourceKind: "project"})
	if len(alternateUsage.Items) != 1 || alternateUsage.Items[0].ID != mapped.ID || len(alternateUsage.Items[0].References) != 6 {
		t.Fatalf("project group mapping did not use the currently effective target group: %+v", alternateUsage)
	}
	_, err = repo.Definition.SpacePermissionGroupUsage(ctx, definitionActorForAPITest(t, owner), space.ID, foreignGroup.ID, definitionfixture.PermissionGroupUsageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "permission_group_not_found")
	for _, check := range []struct {
		actor testworld.Actor
		code  int
	}{{ordinary, http.StatusForbidden}, {projectAdmin, http.StatusNotFound}, {foreign, http.StatusNotFound},
		{testworld.Actor{TenantID: owner.TenantID, AppID: "app", InstallationID: "scope-app"}, http.StatusForbidden}} {
		_, err = repo.Definition.SpacePermissionGroupUsage(ctx, definitionActorForAPITest(t, check.actor), space.ID, group.ID, definitionfixture.PermissionGroupUsageQuery{})
		requireStatus(t, err, check.code)
	}
	_, err = repo.Definition.UpdateSpaceUserGroup(ctx, definitionActorForAPITest(t, owner), space.ID, group.ID, identityfixture.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: false, MemberIDs: group.MemberIDs,
	})
	must(t, err)

	server := memberTestHandler(t, repo, spaceAdmin, api.Config{})
	req := httptest.NewRequest(http.MethodGet, "/open/v1/spaces/"+space.ID+"/permission-groups/"+group.ID+"/usage?sourceKind=project", nil)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, req)
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("admin HTTP did not expose the scoped no-store usage response: %d %s", response.Code, response.Body)
	}
	var inactive definitionfixture.PermissionGroupUsagePage
	must(t, json.Unmarshal(response.Body.Bytes(), &inactive))
	if inactive.Active || len(inactive.Items) != 2 {
		t.Fatalf("disabled group lost its configured locations: %+v", inactive)
	}
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, owner), owned.ID, spaceAdmin.MemberID, "viewer")
	must(t, err)
	if demoted := list(spaceAdmin, group.ID, definitionfixture.PermissionGroupUsageQuery{SourceKind: "project"}); len(demoted.Items) != 0 {
		t.Fatalf("space administrator retained inspection after project role was removed: %+v", demoted)
	}

	inherited := testworld.Actor{TenantID: owner.TenantID, MemberID: "fang"}
	directory, err := repo.Identity.ReplaceOrganizationDirectory(ctx, identityTestSubject(t, owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{
		Departments: []identityfixture.OrganizationDepartmentInput{{Key: "group-review", Name: "权限配置复核", Active: true,
			MemberIDs: []string{inherited.MemberID}}},
	})
	must(t, err)
	grants, err := repo.Definition.ReplaceSpaceDepartmentGrants(ctx, definitionActorForAPITest(t, owner), space.ID, definitionfixture.SpaceDepartmentGrantsInput{
		AdminDepartmentIDs: []string{directory.Departments[0].ID}, MemberDepartmentIDs: []string{},
	})
	must(t, err)
	inheritedView := list(inherited, group.ID, definitionfixture.PermissionGroupUsageQuery{})
	if len(inheritedView.Items) != 4 || slices.ContainsFunc(inheritedView.Items, func(item definitionfixture.PermissionGroupUsageSource) bool {
		return item.Kind == "project"
	}) {
		t.Fatalf("inherited space admin got incorrect source scope: %+v", inheritedView)
	}
	inheritedFirst := list(inherited, group.ID, definitionfixture.PermissionGroupUsageQuery{Limit: 1})
	_, err = repo.Definition.ReplaceSpaceDepartmentGrants(ctx, definitionActorForAPITest(t, owner), space.ID, definitionfixture.SpaceDepartmentGrantsInput{
		Revision: grants.Revision, AdminDepartmentIDs: []string{}, MemberDepartmentIDs: []string{},
	})
	must(t, err)
	_, err = repo.Definition.SpacePermissionGroupUsage(ctx, definitionActorForAPITest(t, inherited), space.ID, group.ID, definitionfixture.PermissionGroupUsageQuery{Cursor: inheritedFirst.NextCursor})
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")

	_, err = repo.Definition.SetSpaceMember(ctx, definitionActorForAPITest(t, owner), space.ID, spaceAdmin.MemberID, "member")
	must(t, err)
	_, err = repo.Definition.SpacePermissionGroupUsage(ctx, definitionActorForAPITest(t, spaceAdmin), space.ID, group.ID, definitionfixture.PermissionGroupUsageQuery{Cursor: first.NextCursor})
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
}
