package store_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
	"ones.local/backend/internal/testworld/identityfixture"
)

func TestSpacePermissionGroupUsageOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newIdentityStoreForTest(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	spaceAdmin := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	projectAdmin := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	ordinary := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	foreign := permissionGroupFixture(t, db, repo, owner)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "权限组来源")
	must(t, err)
	sibling, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "邻接空间")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, spaceAdmin.MemberID, "admin")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, ordinary.MemberID, "member")
	must(t, err)
	group, err := definitionServiceForTest(repo).CreateSpaceUserGroup(ctx, definitionActorForTest(owner), space.ID, store.CreateTenantPermissionGroupInput{
		Name: "采购组", MemberIDs: []string{ordinary.MemberID},
	})
	must(t, err)
	alternate, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(owner), owner.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "映射到全局组", MemberIDs: []string{ordinary.MemberID},
	})
	must(t, err)
	foreignGroup, err := definitionServiceForTest(repo).CreateSpaceUserGroup(ctx, definitionActorForTest(owner), sibling.ID, store.CreateTenantPermissionGroupInput{Name: "相邻空间组"})
	must(t, err)

	const privatePolicyValue = "hidden-condition-payload-marker"
	makeDefinition := func(typeName string) store.ProjectDefinition {
		return store.ProjectDefinition{Revision: 1,
			Fields: []store.ProjectField{
				{ID: "report", Key: "report", Name: "报价记录", Kind: "text"},
				{ID: "classification", Key: "classification", Name: "业务分类", Kind: "text"},
			},
			Types: []store.ProjectWorkItemType{{ID: "order", Key: "order", Name: typeName, ReadGroupIDs: []string{group.ID},
				FieldBindings: []store.ProjectFieldBinding{{FieldID: "report", ReadGroupIDs: []string{group.ID}, WriteGroupIDs: []string{group.ID}}, {FieldID: "classification"}},
				VisibilityRules: []store.WorkItemVisibilityRule{{ID: "restricted-orders", Name: "限制订单可见性", Match: "all", GroupIDs: []string{group.ID},
					Conditions: []store.WorkItemVisibilityCondition{{FieldID: "classification", Operator: "equals", Value: json.RawMessage(`"` + privatePolicyValue + `"`)}},
				}},
				ActionPolicy: &store.WorkItemActionPolicy{
					Create: &store.WorkItemActionRule{GroupIDs: []string{group.ID}},
					Export: &store.WorkItemActionRule{GroupIDs: []string{group.ID}},
				},
			}},
		}
	}
	shared := makeDefinition("共享发布的订单")
	published := publishDefinitionFixture(t, repo, owner, space.ID, shared)
	sharedDraft, err := definitionFixtureDraft(ctx, repo, owner, space.ID)
	must(t, err)
	sharedDraft.Types[0].Name = "共享草稿中的订单"
	sharedDraft, err = saveDefinitionFixtureDraft(ctx, repo, owner, space.ID, sharedDraft)
	must(t, err)

	createProject := func(name string, mappings map[string]string) store.Project {
		t.Helper()
		input := definitionProjectInput(t, repo, owner, name, space.ID, published.Revision)
		input.GroupMappings = mappings
		preview, err := previewProjectInOwnSpace(repo, ctx, owner, input)
		must(t, err)
		if !preview.CanCreate {
			t.Fatalf("project fixture cannot be created: %+v", preview)
		}
		input.PreviewHash = preview.PreviewHash
		project, err := createProjectInOwnSpace(repo, ctx, owner, input)
		must(t, err)
		return project
	}
	owned := createProject("可管理的本地定义项目", nil)
	hidden := createProject("hidden-project-name-marker", nil)
	mapped := createProject("已映射权限组的项目", map[string]string{group.ID: alternate.ID})
	empty, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), store.CreateProjectInput{Name: "空白项目", SpaceID: space.ID})
	must(t, err)
	for _, project := range []store.Project{owned, mapped, empty} {
		_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), project.ID, spaceAdmin.MemberID, "admin")
		must(t, err)
	}
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), owned.ID, projectAdmin.MemberID, "admin")
	must(t, err)

	projectDraft, err := definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(owner), owned.ID)
	must(t, err)
	projectDraft, err = definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(owner), owned.ID, store.SaveProjectDefinitionDraftInput{
		Revision: projectDraft.Revision, BaseProjectRevision: projectDraft.BaseProjectRevision,
		Configuration: makeDefinition("项目现用的自有订单定义"),
	})
	must(t, err)
	projectCurrent, err := definitionServiceForTest(repo).PublishProjectDefinitionDraft(ctx, definitionActorForTest(owner), owned.ID, store.PublishProjectDefinitionDraftInput{
		Revision: projectDraft.Revision, BaseProjectRevision: projectDraft.BaseProjectRevision,
	})
	must(t, err)
	projectCurrent.Modules = []store.Module{{ID: "orders", TypeID: "order", Name: "订单入口", VisibleGroupIDs: []string{group.ID}}}
	projectCurrent, err = definitionServiceForTest(repo).PublishConfig(ctx, definitionActorForTest(owner), owned.ID, projectContent(projectCurrent))
	must(t, err)
	projectDraft, err = definitionServiceForTest(repo).ProjectDefinitionDraft(ctx, definitionActorForTest(owner), owned.ID)
	must(t, err)
	projectDraft, err = definitionServiceForTest(repo).SaveProjectDefinitionDraft(ctx, definitionActorForTest(owner), owned.ID, store.SaveProjectDefinitionDraftInput{
		Revision: projectDraft.Revision, BaseProjectRevision: projectCurrent.Revision,
		Configuration: makeDefinition("项目草稿中的订单定义"),
	})
	must(t, err)

	template, err := definitionServiceForTest(repo).CreateTemplate(ctx, definitionActorForTest(owner), store.CreateTemplateInput{
		Name: "空间模板", SpaceID: space.ID, DraftOnly: true,
	})
	must(t, err)
	templateDefinition := makeDefinition("模板发布的订单")
	modules := []store.Module{{ID: "template-orders", TypeID: "order", Name: "模板订单入口", VisibleGroupIDs: []string{group.ID}}}
	templateDraft, err := definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: 1, Name: template.Name, Definition: &templateDefinition, Modules: &modules,
	})
	must(t, err)
	templateRelease, err := definitionServiceForTest(repo).PublishTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.PublishProjectTemplateDraftInput{DraftRevision: templateDraft.DraftRevision})
	must(t, err)
	templateDefinition.Types[0].Name = "模板草稿中的订单"
	templateDraft, err = definitionServiceForTest(repo).SaveTemplateDraft(ctx, definitionActorForTest(owner), template.ID, store.SaveProjectTemplateDraftInput{
		DraftRevision: templateDraft.DraftRevision, Name: "待发布模板名称", Definition: &templateDefinition,
	})
	must(t, err)

	list := func(actor store.Principal, groupID string, query definitionfixture.PermissionGroupUsageQuery) definitionfixture.PermissionGroupUsagePage {
		t.Helper()
		page, err := definitionServiceForTest(repo).SpacePermissionGroupUsage(ctx, definitionActorForTest(actor), space.ID, groupID, query)
		must(t, err)
		return page
	}
	query := definitionfixture.PermissionGroupUsageQuery{Limit: 1}
	first := list(spaceAdmin, group.ID, query)
	if first.GroupID != group.ID || !first.Active || first.NextCursor == "" || len(first.Items) != 1 {
		t.Fatalf("expected the first authorized source and cursor: %+v", first)
	}
	for _, check := range []struct {
		actor store.Principal
		group string
		kind  string
	}{{owner, group.ID, ""}, {spaceAdmin, alternate.ID, ""}, {spaceAdmin, group.ID, "template"}} {
		_, err := definitionServiceForTest(repo).SpacePermissionGroupUsage(ctx, definitionActorForTest(check.actor), space.ID, check.group,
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
	sharedTemplate, err := definitionTemplate(ctx, repo, owner, space.ID, published.Revision)
	must(t, err)
	if len(sources) != 6 || !sawEmptyContinuation {
		t.Fatalf("expected six distinct authorized matching versions and a bounded unmatched scan: %+v", sources)
	}
	expected := []struct {
		kind, id, state, typeName string
		revision                  int64
		module                    bool
	}{
		{"template", sharedTemplate.ID, "draft", "共享发布的订单", templateDraftRevision(t, repo, owner, sharedTemplate.ID), false},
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
	_, err = definitionServiceForTest(repo).SpacePermissionGroupUsage(ctx, definitionActorForTest(owner), space.ID, foreignGroup.ID, definitionfixture.PermissionGroupUsageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "permission_group_not_found")
	for _, check := range []struct {
		actor store.Principal
		code  int
	}{{ordinary, http.StatusForbidden}, {projectAdmin, http.StatusNotFound}, {foreign, http.StatusNotFound},
		{store.Principal{TenantID: owner.TenantID, AppID: "app"}, http.StatusForbidden}} {
		_, err = definitionServiceForTest(repo).SpacePermissionGroupUsage(ctx, definitionActorForTest(check.actor), space.ID, group.ID, definitionfixture.PermissionGroupUsageQuery{})
		requireStatus(t, err, check.code)
	}
	_, err = definitionServiceForTest(repo).UpdateSpaceUserGroup(ctx, definitionActorForTest(owner), space.ID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: false, MemberIDs: group.MemberIDs,
	})
	must(t, err)

	server := memberAPI(t, repo, spaceAdmin)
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
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(owner), owned.ID, spaceAdmin.MemberID, "viewer")
	must(t, err)
	if demoted := list(spaceAdmin, group.ID, definitionfixture.PermissionGroupUsageQuery{SourceKind: "project"}); len(demoted.Items) != 0 {
		t.Fatalf("space administrator retained inspection after project role was removed: %+v", demoted)
	}

	inherited := store.Principal{TenantID: owner.TenantID, MemberID: "fang"}
	directory, err := identityServiceForTest(repo).ReplaceOrganizationDirectory(ctx, identitySubjectForTest(owner), owner.RequestID, identityfixture.OrganizationDirectoryInput{
		Departments: []identityfixture.OrganizationDepartmentInput{{Key: "group-review", Name: "权限配置复核", Active: true,
			MemberIDs: []string{inherited.MemberID}}},
	})
	must(t, err)
	grants, err := definitionServiceForTest(repo).ReplaceSpaceDepartmentGrants(ctx, definitionActorForTest(owner), space.ID, definitionfixture.SpaceDepartmentGrantsInput{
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
	_, err = definitionServiceForTest(repo).ReplaceSpaceDepartmentGrants(ctx, definitionActorForTest(owner), space.ID, definitionfixture.SpaceDepartmentGrantsInput{
		Revision: grants.Revision, AdminDepartmentIDs: []string{}, MemberDepartmentIDs: []string{},
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).SpacePermissionGroupUsage(ctx, definitionActorForTest(inherited), space.ID, group.ID, definitionfixture.PermissionGroupUsageQuery{Cursor: inheritedFirst.NextCursor})
	requireDomainError(t, err, http.StatusNotFound, "space_not_found")

	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, spaceAdmin.MemberID, "member")
	must(t, err)
	_, err = definitionServiceForTest(repo).SpacePermissionGroupUsage(ctx, definitionActorForTest(spaceAdmin), space.ID, group.ID, definitionfixture.PermissionGroupUsageQuery{Cursor: first.NextCursor})
	requireDomainError(t, err, http.StatusForbidden, "space_admin_required")
}
