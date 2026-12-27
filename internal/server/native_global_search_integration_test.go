package server_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/attachmentfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/searchfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

const searchWorkItems = "work_items"

func querySearchWorkItems(t *testing.T, repo *projectfixture.World, actor testworld.Actor, input searchfixture.GlobalSearchInput) searchfixture.SearchGroup {
	t.Helper()
	input.Categories = []string{searchWorkItems}
	result, err := globalSearchNative(t, repo, t.Context(), actor, input)
	must(t, err)
	return searchWorkItemGroup(t, result)
}

func assertSearchItemIDs(t *testing.T, group searchfixture.SearchGroup, total int, ids ...string) {
	t.Helper()
	got := make([]string, 0, len(group.Items))
	for _, item := range group.Items {
		got = append(got, item.ID)
	}
	if !slices.Equal(got, ids) {
		t.Fatalf("search returned IDs %v, want %v (items: %+v)", got, ids, group.Items)
	}
	if group.Total == nil || *group.Total != total || group.TotalIsLowerBound {
		t.Fatalf("expected exact visible total %d, got %+v", total, group)
	}
}

func newSearchAcceptanceProject(t *testing.T, repo *projectfixture.World, admin testworld.Actor,
	name string, definition configmodel.ProjectDefinition,
) definitionmodel.Project {
	t.Helper()
	project, err := viewFixtureProject(t, repo, t.Context(), admin, configmodel.CreateProjectInput{Name: name})
	must(t, err)
	_, err = publishAPITestDefinition(t.Context(), repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	return project
}

func searchFixtureTimes(t *testing.T, db *sql.DB, actor testworld.Actor, projectID, recordID string, createdAt, updatedAt time.Time) {
	t.Helper()
	_, err := db.ExecContext(t.Context(), `WITH item AS (
		UPDATE records SET created_at=$4,updated_at=$5,record_header_changed_at=$5
		WHERE (tenant_id,project_id,id)=($1,$2,$3) RETURNING tenant_id,project_id,id
	)
	UPDATE record_field_clocks clock SET changed_at=$4 FROM item
	WHERE (clock.tenant_id,clock.project_id,clock.record_id)=(item.tenant_id,item.project_id,item.id)`, actor.TenantID, projectID, recordID, createdAt, updatedAt)
	must(t, err)
}

func searchFixtureRecord(t *testing.T, repo *projectfixture.World, actor testworld.Actor, projectID string, input workitemmodel.CreateWorkItemInput) workitemmodel.Record {
	t.Helper()
	record, err := createAPITestRecord(t, repo.WorkItems, t.Context(), actor, projectID, input, "")
	must(t, err)
	return record
}

func TestGlobalSearchRanksMatchesAndPaginatesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	definition := projectfixture.SampleDefinition()
	definition.Fields[1].Kind = "rich_text"
	project := newSearchAcceptanceProject(t, repo, admin, "搜索排序验收", definition)
	created := time.Date(2026, time.January, 1, 12, 0, 0, 0, time.UTC)
	add := func(title string, updateHour int, description string) workitemmodel.Record {
		t.Helper()
		input := workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title}
		if description != "" {
			raw, err := json.Marshal(description)
			must(t, err)
			input.Values = map[string]json.RawMessage{"evidence": raw}
		}
		record := searchFixtureRecord(t, repo, admin, project.ID, input)
		searchFixtureTimes(t, db, admin, project.ID, record.ID, created, created.Add(time.Duration(updateHour)*time.Hour))
		return record
	}
	exact := add("共用词", 1, "")
	prefixOlder := add("共用词甲", 2, "")
	prefixNewer := add("共用词乙", 3, "")
	contains := add("标题共用词", 6, "")
	description := add("说明载体", 9, "前言 **共用词** 结尾")
	commented := add("评论载体", 8, "")
	_, err := repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, commented.ID, workitemfixture.CreateRecordCommentInput{
		Body: "处理记录 **共用词** 用于校验",
	}, "")
	must(t, err)
	searchFixtureTimes(t, db, admin, project.ID, commented.ID, created, created.Add(8*time.Hour))

	request := searchfixture.GlobalSearchInput{Query: "共用词", ProjectIDs: []string{project.ID}, Limit: 2}
	first := querySearchWorkItems(t, repo, admin, request)
	assertSearchItemIDs(t, first, 6, exact.ID, prefixNewer.ID)
	if first.NextCursor == "" {
		t.Fatal("first page lacks a work item cursor")
	}
	request.Cursors = map[string]string{searchWorkItems: first.NextCursor}
	second := querySearchWorkItems(t, repo, admin, request)
	assertSearchItemIDs(t, second, 6, prefixOlder.ID, contains.ID)
	if second.NextCursor == "" || second.NextCursor == first.NextCursor {
		t.Fatal("second page lacks a new work item cursor")
	}
	request.Cursors[searchWorkItems] = second.NextCursor
	third := querySearchWorkItems(t, repo, admin, request)
	assertSearchItemIDs(t, third, 6, description.ID, commented.ID)
	if third.NextCursor != "" {
		t.Fatal("last page returned a continuation")
	}
	for index, scope := range []string{"description", "comment"} {
		item := third.Items[index]
		if item.ProjectID != project.ID || item.SpaceID != project.SpaceID || item.TypeID != "bug" ||
			item.Status != "open" || item.StatusCategory != "todo" || !item.CreatedAt.Equal(created) ||
			!slices.Equal(item.MatchedScopes, []string{scope}) {
			t.Fatalf("missing source metadata on %s hit: %+v", scope, item)
		}
		text := []rune(item.Snippet.Text)
		if strings.Contains(item.Snippet.Text, "**") || len(item.Snippet.Highlights) != 1 {
			t.Fatalf("expected one Markdown-free highlight: %+v", item.Snippet)
		}
		highlight := item.Snippet.Highlights[0]
		if highlight.Start < 0 || highlight.End > len(text) || highlight.Start >= highlight.End ||
			string(text[highlight.Start:highlight.End]) != "共用词" {
			t.Fatalf("highlight does not locate the Chinese query: %+v", item.Snippet)
		}
	}
	for _, short := range []string{"共", "共用"} {
		group := querySearchWorkItems(t, repo, admin, searchfixture.GlobalSearchInput{Query: short, ProjectIDs: []string{project.ID}})
		assertSearchItemIDs(t, group, 3, prefixNewer.ID, prefixOlder.ID, exact.ID)
	}

	pinyin := add("接口评审", 4, "")
	literal := add("ＪＫＰＳ", 2, "")
	asciiContains := add("标题jkps值", 1, "")
	initials := querySearchWorkItems(t, repo, admin, searchfixture.GlobalSearchInput{Query: "ＪＫＰＳ", ProjectIDs: []string{project.ID}})
	assertSearchItemIDs(t, initials, 3, literal.ID, asciiContains.ID, pinyin.ID)
	full := querySearchWorkItems(t, repo, admin, searchfixture.GlobalSearchInput{Query: "jiekoupingshen", ProjectIDs: []string{project.ID}})
	assertSearchItemIDs(t, full, 1, pinyin.ID)
	partial := querySearchWorkItems(t, repo, admin, searchfixture.GlobalSearchInput{Query: "kou ping", ProjectIDs: []string{project.ID}})
	assertSearchItemIDs(t, partial, 1, pinyin.ID)
	if snippet := partial.Items[0].Snippet; snippet.Text != "接口评审" ||
		!slices.Equal(snippet.Highlights, []searchfixture.SearchHighlight{{Start: 1, End: 3}}) {
		t.Fatalf("Pinyin match did not highlight the corresponding Han characters: %+v", snippet)
	}
	suggestions, err := suggestSearchNative(t, repo, ctx, admin, "jkps")
	must(t, err)
	items := searchWorkItemGroup(t, suggestions).Items
	if !slices.ContainsFunc(items, func(item searchfixture.SearchItem) bool { return item.ID == pinyin.ID }) {
		t.Fatalf("suggestions lacked the Pinyin hit: %+v", items)
	}
	for index, title := range []string{"共用词一", "共用词二", "共用词三"} {
		add(title, index+10, "")
	}
	suggestions, err = suggestSearchNative(t, repo, ctx, admin, "共用词")
	must(t, err)
	items = searchWorkItemGroup(t, suggestions).Items
	if len(items) != 5 || items[0].ID != exact.ID {
		t.Fatalf("suggestions violated ranking or the per-group limit: %+v", items)
	}
	for _, item := range items {
		if item.ID == description.ID || item.ID == commented.ID || !slices.Equal(item.MatchedScopes, []string{"title"}) {
			t.Fatalf("suggestions used a non-title fragment: %+v", item)
		}
	}

	multiple := add("多片段词", 4, "正文提及多片段词")
	_, err = repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, multiple.ID, workitemfixture.CreateRecordCommentInput{
		Body: "评论提及多片段词",
	}, "")
	must(t, err)
	group := querySearchWorkItems(t, repo, admin, searchfixture.GlobalSearchInput{Query: multiple.Title, ProjectIDs: []string{project.ID}})
	assertSearchItemIDs(t, group, 1, multiple.ID)
	scopes := slices.Clone(group.Items[0].MatchedScopes)
	slices.Sort(scopes)
	if !slices.Equal(scopes, []string{"comment", "description", "title"}) || group.Items[0].Snippet.Text != multiple.Title {
		t.Fatalf("a hit did not combine its scopes and choose the top-ranked title: %+v", group.Items[0])
	}
}

func TestGlobalSearchAppliesCurrentRecordAndFragmentPermissionsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "搜索可见范围组", MemberIDs: []string{reader.MemberID},
	})
	must(t, err)
	definition := projectfixture.SampleDefinition()
	definition.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "public-note"}, configmodel.ProjectFieldBinding{FieldID: "group-note", ReadGroupIDs: []string{group.ID}})
	definition.Fields = append(definition.Fields,
		configmodel.ProjectField{ID: "public-note", Key: "public-note", Name: "公开说明", Kind: "text"},
		configmodel.ProjectField{ID: "group-note", Key: "group-note", Name: "组内说明", Kind: "text"})
	definition.Types[1].Visibility = "participants"
	definition.Types = append(definition.Types,
		configmodel.ProjectWorkItemType{ID: "group-only", Key: "group-only", Name: "组内条目", ReadGroupIDs: []string{group.ID}},
		configmodel.ProjectWorkItemType{ID: "audience-only", Key: "audience-only", Name: "受众条目", RoleIDs: []string{"developer"},
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "closed-audience"}},
			VisibilityRules: []configmodel.WorkItemVisibilityRule{{
				ID: "only-audience", Name: "限制受众", Match: "all", Participants: true,
				Conditions: []configmodel.WorkItemVisibilityCondition{{FieldID: "closed-audience", Operator: "equals", Value: json.RawMessage("true")}},
			}}})
	definition.Fields = append(definition.Fields, configmodel.ProjectField{
		ID: "closed-audience", Key: "closed-audience", Name: "限制受众", Kind: "boolean",
	})
	project := newSearchAcceptanceProject(t, repo, admin, "搜索权限验收", definition)
	otherProject := newSearchAcceptanceProject(t, repo, admin, "搜索另一项目", projectfixture.SampleDefinition())
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID, "editor")
	must(t, err)
	create := func(input workitemmodel.CreateWorkItemInput) workitemmodel.Record {
		t.Helper()
		return searchFixtureRecord(t, repo, admin, project.ID, input)
	}
	public := create(workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "公开记录", Values: map[string]json.RawMessage{
		"evidence": json.RawMessage(`"隐藏材料 共用证据 机密原文"`), "public-note": json.RawMessage(`"公开材料 共用证据"`),
		"group-note": json.RawMessage(`"权限组凭证"`),
	}})
	privateField := create(workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "隐藏字段载体",
		Values:          map[string]json.RawMessage{"evidence": json.RawMessage(`"共用证据"`)},
		RoleAssignments: map[string][]string{"qa": {reader.MemberID}},
	})
	groupOnly := create(workitemmodel.CreateWorkItemInput{TypeID: "group-only", Title: "权限组可见项目"})
	participant := create(workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: "参与人可见项目", AssigneeIDs: []string{reader.MemberID}})
	audience := create(workitemmodel.CreateWorkItemInput{TypeID: "audience-only", Title: "规则限制可见项目",
		Values: map[string]json.RawMessage{"closed-audience": json.RawMessage("true")},
	})
	publicAudience := create(workitemmodel.CreateWorkItemInput{TypeID: "audience-only", Title: "规则公开可见项目"})
	other := searchFixtureRecord(t, repo, admin, otherProject.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: public.Title})
	archived := create(workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "归档搜索只对成员可用"})
	_, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	for _, record := range []workitemmodel.Record{public, audience} {
		_, err := repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, workitemfixture.CreateRecordCommentInput{
			Body: "**评论检索标记**",
		}, "")
		must(t, err)
	}

	query := func(actor testworld.Actor, text string, scopes ...string) searchfixture.SearchGroup {
		t.Helper()
		return querySearchWorkItems(t, repo, actor, searchfixture.GlobalSearchInput{Query: text, MatchScopes: scopes})
	}
	hits := query(reader, "共用证据", "description")
	if hits.Total == nil || *hits.Total != 2 || len(hits.Items) != 2 {
		t.Fatalf("role holder's visible description count is wrong: %+v", hits)
	}
	publicIndex := slices.IndexFunc(hits.Items, func(item searchfixture.SearchItem) bool { return item.ID == public.ID })
	if publicIndex < 0 || !strings.Contains(hits.Items[publicIndex].Snippet.Text, "公开材料") ||
		strings.Contains(hits.Items[publicIndex].Snippet.Text, "机密原文") {
		t.Fatalf("an unreadable description supplied a snippet: %+v", hits.Items)
	}
	assertSearchItemIDs(t, query(reader, "机密原文"), 0)
	assertSearchItemIDs(t, query(reader, "权限组凭证"), 1, public.ID)
	assertSearchItemIDs(t, query(reader, groupOnly.Title), 1, groupOnly.ID)
	assertSearchItemIDs(t, query(reader, participant.Title), 1, participant.ID)
	assertSearchItemIDs(t, query(reader, audience.Title), 0)
	assertSearchItemIDs(t, query(reader, publicAudience.Title), 1, publicAudience.ID)
	assertSearchItemIDs(t, query(reader, "评论检索标记", "comment"), 1, public.ID)

	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, privateField.ID, workitemtx.UpdateRecordTxInput{
		Revision: privateField.Revision, RoleAssignments: map[string][]string{"qa": {}},
	})
	must(t, err)
	assertSearchItemIDs(t, query(reader, "共用证据", "description"), 1, public.ID)
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, participant.ID, workitemtx.UpdateRecordTxInput{
		Revision: participant.Revision, AssigneeIDs: []string{},
	})
	must(t, err)
	assertSearchItemIDs(t, query(reader, participant.Title), 0)
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, group.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{},
	})
	must(t, err)
	assertSearchItemIDs(t, query(reader, groupOnly.Title), 0)
	assertSearchItemIDs(t, query(reader, "权限组凭证"), 0)

	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeProjectsRead}
	appDef, err := repo.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "搜索授权应用", Scopes: scopes})
	must(t, err)
	installation, err := repo.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: appDef.ID, Scopes: scopes})
	must(t, err)
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	token := func(requested []string) testworld.Actor {
		t.Helper()
		credential, err := repo.OpenPlatform.IssueApplicationToken(ctx, installation.Installation.TenantID, installation.ClientID, installation.ClientSecret, requested)
		must(t, err)
		actor, err := resolveSearchInstallation(repo, ctx, credential.AccessToken)
		must(t, err)
		return actor
	}
	app := token(scopes)
	mixed := app
	mixed.MemberID = reader.MemberID
	missingAppID := app
	missingAppID.AppID = ""
	for _, actor := range []testworld.Actor{mixed, missingAppID} {
		_, err = globalSearchNative(t, repo, ctx, actor, searchfixture.GlobalSearchInput{Query: public.Title})
		requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
		_, err = suggestSearchNative(t, repo, ctx, actor, public.Title)
		requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	}
	missingMember := testworld.Actor{TenantID: reader.TenantID}
	_, err = globalSearchNative(t, repo, ctx, missingMember, searchfixture.GlobalSearchInput{Query: public.Title})
	requireDomainError(t, err, http.StatusForbidden, "tenant_membership_required")
	_, err = suggestSearchNative(t, repo, ctx, missingMember, "")
	requireDomainError(t, err, http.StatusForbidden, "tenant_membership_required")

	assertSearchItemIDs(t, query(app, public.Title), 1, public.ID)
	suggested, err := suggestSearchNative(t, repo, ctx, app, public.Title)
	must(t, err)
	if group := searchWorkItemGroup(t, suggested); len(group.Items) != 1 || group.Items[0].ID != public.ID {
		t.Fatalf("unexpected application suggestion before project revocation: %+v", group)
	}
	assertSearchItemIDs(t, query(app, "共用证据", "description"), 1, public.ID)
	assertSearchItemIDs(t, query(app, "评论检索标记", "comment"), 0)
	assertSearchItemIDs(t, query(app, audience.Title), 0)
	archiveSearch := searchfixture.GlobalSearchInput{Query: archived.Title, IncludeArchived: true}
	assertSearchItemIDs(t, querySearchWorkItems(t, repo, admin, archiveSearch), 1, archived.ID)
	assertSearchItemIDs(t, querySearchWorkItems(t, repo, app, archiveSearch), 0)
	_, err = globalSearchNative(t, repo, ctx, token([]string{openplatformbiz.ApplicationScopeProjectsRead}), searchfixture.GlobalSearchInput{
		Query: public.Title, Categories: []string{searchWorkItems},
	})
	requireDomainError(t, err, http.StatusForbidden, "insufficient_scope")

	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), otherProject.ID, reader.MemberID, "viewer")
	must(t, err)
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID))
	assertSearchItemIDs(t, query(reader, public.Title), 1, other.ID)
	must(t, repo.OpenPlatform.RemoveApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, project.ID))
	assertSearchItemIDs(t, query(app, public.Title), 0)
	suggested, err = suggestSearchNative(t, repo, ctx, app, public.Title)
	must(t, err)
	if group := searchWorkItemGroup(t, suggested); len(group.Items) != 0 {
		t.Fatalf("revoked project grant still contributes suggestions: %+v", group)
	}
	must(t, repo.OpenPlatform.UninstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID))
	_, err = globalSearchNative(t, repo, ctx, app, searchfixture.GlobalSearchInput{Query: public.Title})
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	_, err = suggestSearchNative(t, repo, ctx, app, "")
	requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
}

func TestGlobalSearchComposesScopesFiltersAndLifecycleOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	project := newSearchAcceptanceProject(t, repo, admin, "搜索筛选项目", projectfixture.SampleDefinition())
	otherProject := newSearchAcceptanceProject(t, repo, admin, "搜索筛选另一空间", projectfixture.SampleDefinition())
	_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "editor")
	must(t, err)

	create := func(actor testworld.Actor, scope definitionmodel.Project, kind, suffix string, assignees ...string) workitemmodel.Record {
		t.Helper()
		return searchFixtureRecord(t, repo, actor, scope.ID, workitemmodel.CreateWorkItemInput{
			TypeID: kind, Title: "日期筛选 " + suffix, AssigneeIDs: assignees,
		})
	}
	first := create(admin, project, "bug", "中间", member.MemberID)
	otherCreator := create(member, project, "bug", "另一创建人")
	otherType := create(admin, project, "requirement", "另一类型", member.MemberID)
	completed := create(admin, project, "bug", "完成", member.MemberID)
	archived := create(admin, project, "bug", "归档")
	deleted := create(admin, project, "bug", "删除")
	outsideScope := create(admin, otherProject, "bug", "另一空间")

	closed := "closed"
	completed, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, completed.ID, workitemtx.UpdateRecordTxInput{
		Revision: completed.Revision, Status: &closed,
	})
	must(t, err)
	archived, err = repo.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, archived.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, archived.ID), true)
	must(t, err)
	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, deleted.ID, lifecycleFixtureRevision(t, repo, admin, project.ID, deleted.ID)))

	base := time.Date(2026, time.February, 1, 0, 0, 0, 0, time.UTC)
	for index, item := range []workitemmodel.Record{first, otherCreator, otherType, completed, archived, deleted} {
		created := base.Add(time.Duration(index) * time.Hour)
		searchFixtureTimes(t, db, admin, project.ID, item.ID, created, created.Add(24*time.Hour))
	}
	searchFixtureTimes(t, db, admin, otherProject.ID, outsideScope.ID, base, base.Add(24*time.Hour+time.Minute))

	all := searchfixture.GlobalSearchInput{Query: "日期筛选", MatchScopes: []string{"title"}}
	assertSearchItemIDs(t, querySearchWorkItems(t, repo, admin, all), 4, otherType.ID, otherCreator.ID, outsideScope.ID, first.ID)
	space := all
	space.SpaceIDs = []string{project.SpaceID}
	assertSearchItemIDs(t, querySearchWorkItems(t, repo, admin, space), 3, otherType.ID, otherCreator.ID, first.ID)
	space.IncludeCompleted, space.IncludeArchived = true, true
	full := querySearchWorkItems(t, repo, admin, space)
	assertSearchItemIDs(t, full, 5, archived.ID, completed.ID, otherType.ID, otherCreator.ID, first.ID)
	if !full.Items[0].Archived || full.Items[1].Archived || full.Items[1].StatusCategory != "done" {
		t.Fatalf("archived/completed labels are incorrect: %+v", full.Items[:2])
	}
	if full.Items[0].APIPath != "/open/v1/projects/"+project.ID+"/records/archived" {
		t.Fatalf("archived result has an invalid access path: %+v", full.Items[0])
	}

	createdFrom, createdTo := base.Add(-time.Minute), base.Add(30*time.Minute)
	updatedFrom, updatedTo := base.Add(23*time.Hour), base.Add(24*time.Hour+30*time.Minute)
	exact := searchfixture.GlobalSearchInput{
		Query: "日期筛选", ProjectIDs: []string{project.ID}, TypeIDs: []string{"bug"},
		CreatorIDs: []string{admin.MemberID}, ParticipantIDs: []string{member.MemberID},
		CreatedFrom: &createdFrom, CreatedTo: &createdTo, UpdatedFrom: &updatedFrom, UpdatedTo: &updatedTo,
		IncludeCompleted: true, IncludeArchived: true,
	}
	assertSearchItemIDs(t, querySearchWorkItems(t, repo, admin, exact), 1, first.ID)
	exact.CreatedFrom, exact.CreatedTo = nil, nil
	assertSearchItemIDs(t, querySearchWorkItems(t, repo, admin, exact), 1, first.ID)
	exact.UpdatedFrom, exact.UpdatedTo = nil, nil
	assertSearchItemIDs(t, querySearchWorkItems(t, repo, admin, exact), 2, completed.ID, first.ID)
	exact.CreatorIDs, exact.ParticipantIDs = []string{member.MemberID}, nil
	assertSearchItemIDs(t, querySearchWorkItems(t, repo, admin, exact), 1, otherCreator.ID)
	exact.CreatorIDs, exact.TypeIDs, exact.ParticipantIDs = nil, []string{"requirement"}, []string{member.MemberID}
	assertSearchItemIDs(t, querySearchWorkItems(t, repo, admin, exact), 1, otherType.ID)
}

func TestGlobalSearchForcesCustomPlanModeOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	db.SetMaxOpenConns(1)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project := newSearchAcceptanceProject(t, repo, admin, "自定义计划模式验证", projectfixture.SampleDefinition())
	rec := searchFixtureRecord(t, repo, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "接口评审自定义计划验证",
	})

	// Execute more than 5 times on the same pooled connection to pass PostgreSQL's
	// prepared-statement generic-plan threshold (6th execution) and verify stable results.
	for range 8 {
		assertSearchItemIDs(t, querySearchWorkItems(t, repo, admin, searchfixture.GlobalSearchInput{
			Query: "接口评审自定义", ProjectIDs: []string{project.ID},
		}), 1, rec.ID)
	}
	// Verify session-level plan_cache_mode was NOT leaked outside the read-only search transaction.
	var mode string
	must(t, db.QueryRowContext(ctx, `SHOW plan_cache_mode`).Scan(&mode))
	if mode != "auto" {
		t.Fatalf("search leaked plan_cache_mode=%q onto session", mode)
	}
}

func TestGlobalSearchShortSpacedPinyinSkipsTrigramOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project := newSearchAcceptanceProject(t, repo, admin, "拼音短查询边界验证", projectfixture.SampleDefinition())
	han := searchFixtureRecord(t, repo, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "接口评审",
	})
	literal := searchFixtureRecord(t, repo, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: "标题 j k 字面匹配",
	})

	// Spaced 2-char ASCII ("j k") compresses to < 3 chars, so it skips the pg_trgm
	// pinyin branch (consistent with "jk") and only matches literal content.
	assertSearchItemIDs(t, querySearchWorkItems(t, repo, admin, searchfixture.GlobalSearchInput{
		Query: "j k", ProjectIDs: []string{project.ID},
	}), 1, literal.ID)
	// Spaced queries with >= 3 compressed ASCII chars still use trigram pinyin matching.
	assertSearchItemIDs(t, querySearchWorkItems(t, repo, admin, searchfixture.GlobalSearchInput{
		Query: "j k p", ProjectIDs: []string{project.ID},
	}), 1, han.ID)
	assertSearchItemIDs(t, querySearchWorkItems(t, repo, admin, searchfixture.GlobalSearchInput{
		Query: "j k p s", ProjectIDs: []string{project.ID},
	}), 1, han.ID)
}

func TestGlobalSearchAuthorizedPaginationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	definition := projectfixture.SampleDefinition()
	definition.Types[0].FieldBindings[1].ReadRoleIDs = []string{"qa"}
	definition.Types[1].Visibility = "participants"
	project := newSearchAcceptanceProject(t, repo, admin, "分页授权项目", definition)
	outside := newSearchAcceptanceProject(t, repo, admin, "分页项目外项目", definition)
	_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "viewer")
	must(t, err)
	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeProjectsRead}
	credential := installViewFixtureApp(t, repo, admin, project, "分页授权应用", "viewer", scopes)
	application := issueViewFixtureApp(t, repo, credential, scopes)

	const term = "分页边界"
	createdAt := time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC)
	old := searchFixtureRecord(t, repo, admin, project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "bug", Title: term + "早期", Values: map[string]json.RawMessage{"evidence": json.RawMessage(`"内部备忘"`)},
	})
	middle := searchFixtureRecord(t, repo, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: term + "中期"})
	newest := searchFixtureRecord(t, repo, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: term + "近期"})
	private := searchFixtureRecord(t, repo, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "requirement", Title: term})
	other := searchFixtureRecord(t, repo, admin, outside.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: term})
	for i, item := range []struct{ projectID, id string }{
		{project.ID, old.ID}, {project.ID, middle.ID}, {project.ID, newest.ID}, {project.ID, private.ID}, {outside.ID, other.ID},
	} {
		searchFixtureTimes(t, db, admin, item.projectID, item.id, createdAt, createdAt.Add(time.Duration(i)*time.Hour))
	}

	capture := func(t *testing.T, actor testworld.Actor) []testworld.Response {
		t.Helper()
		pages, err := testworld.Capture(testworld.Query{
			Pagination: testworld.Pagination{CursorField: "groups.0.nextCursor"},
			Fetch: func(cursor string) (testworld.Response, error) {
				input := searchfixture.GlobalSearchInput{
					Query: term, Categories: []string{searchfixture.SearchWorkItems}, Limit: 1,
				}
				if cursor != "" {
					input.Cursors = map[string]string{searchfixture.SearchWorkItems: cursor}
				}
				result, err := globalSearchNative(t, repo, ctx, actor, input)
				if err != nil {
					return testworld.Response{}, err
				}
				body, err := json.Marshal(result)
				return testworld.Response{Status: http.StatusOK, ContentType: "application/json", Body: body}, err
			},
		})
		must(t, err)
		wantIDs := []string{newest.ID, middle.ID, old.ID}
		if len(pages) != len(wantIDs) {
			t.Fatalf("expected %d authorized pages, got %d", len(wantIDs), len(pages))
		}
		for i, page := range pages {
			var result searchfixture.GlobalSearchResult
			must(t, json.Unmarshal(page.Body, &result))
			group := searchWorkItemGroup(t, result)
			assertSearchItemIDs(t, group, len(wantIDs), wantIDs[i])
			if !slices.Equal(group.Items[0].MatchedScopes, []string{"title"}) {
				t.Fatalf("page %d returned unexpected match scopes: %v", i+1, group.Items[0].MatchedScopes)
			}
		}
		return pages
	}
	beforeMember, beforeApplication := capture(t, member), capture(t, application)
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, old.ID, workitemtx.UpdateRecordTxInput{
		Revision: old.Revision,
		Values:   map[string]json.RawMessage{"evidence": json.RawMessage(`"分页边界 私有阶段"`)},
	})
	must(t, err)

	adminPage := querySearchWorkItems(t, repo, admin, searchfixture.GlobalSearchInput{Query: term, Limit: 3})
	assertSearchItemIDs(t, adminPage, 5, other.ID, private.ID, old.ID)
	if !slices.Equal(adminPage.Items[2].MatchedScopes, []string{"title", "description"}) ||
		!adminPage.Items[2].UpdatedAt.After(createdAt.Add(2*time.Hour)) {
		t.Fatalf("the privileged edit did not affect its visible match scopes and recency: %+v", adminPage.Items[2])
	}
	must(t, testworld.Equal(beforeMember, capture(t, member)))
	must(t, testworld.Equal(beforeApplication, capture(t, application)))
}

func TestGlobalSearchFindsWorkItemCodesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	definition := projectfixture.SampleDefinition()
	definition.Fields[1].Kind = "rich_text"
	definition.Types[1].Visibility = "participants"
	numbered := func(name string) definitionmodel.Project {
		t.Helper()
		project := newSearchAcceptanceProject(t, repo, admin, name, definition)
		config, err := repo.Definition.Config(ctx, definitionActorForAPITest(t, admin), project.ID)
		must(t, err)
		config.RecordNumberSeries = []configmodel.RecordNumberSeries{{ID: "delivery", Prefix: "STORY", TypeIDs: []string{"bug", "requirement"}}}
		_, err = repo.Definition.PublishConfig(ctx, definitionActorForAPITest(t, admin), project.ID, projectContent(config))
		must(t, err)
		return project
	}
	project, other := numbered("编号搜索验收"), numbered("编号搜索另一项目")
	_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID, "editor")
	must(t, err)

	base := time.Date(2026, time.March, 1, 0, 0, 0, 0, time.UTC)
	var items []workitemmodel.Record
	for number := 1; number <= 12; number++ {
		input := workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "普通事项"}
		switch number {
		case 1:
			input.Values = map[string]json.RawMessage{"evidence": json.RawMessage(`"我就是 STORY-1"`)}
		case 3:
			input.Title = "STORY-1 的后续"
		case 4:
			input.Values = map[string]json.RawMessage{"evidence": json.RawMessage(`"参考 **Story-1** 的 Payment API"`)}
		case 11:
			input.TypeID = "requirement"
		}
		record := searchFixtureRecord(t, repo, admin, project.ID, input)
		searchFixtureTimes(t, db, admin, project.ID, record.ID, base, base.Add(time.Duration(number)*time.Hour))
		items = append(items, record)
	}
	item := func(number int) string { return items[number-1].ID }

	// The full code, codes that start with it, then the texts. No item repeats.
	request := searchfixture.GlobalSearchInput{Query: "Story-1", ProjectIDs: []string{project.ID}, Limit: 2}
	var pages [][]string
	var found []searchfixture.SearchItem
	for {
		group := querySearchWorkItems(t, repo, admin, request)
		if *group.Total != 6 {
			t.Fatalf("total = %d, want 6", *group.Total)
		}
		var page []string
		for _, hit := range group.Items {
			page = append(page, hit.DisplayCode)
		}
		pages, found = append(pages, page), append(found, group.Items...)
		if group.NextCursor == "" {
			break
		}
		request.Cursors = map[string]string{searchWorkItems: group.NextCursor}
	}
	if want := [][]string{{"STORY-1", "STORY-12"}, {"STORY-11", "STORY-10"}, {"STORY-3", "STORY-4"}}; !reflect.DeepEqual(pages, want) {
		t.Fatalf("pages = %v, want %v", pages, want)
	}
	if !slices.Equal(found[0].MatchedScopes, []string{"title", "description"}) || found[0].Snippet.Text != "普通事项" || len(found[0].Snippet.Highlights) != 0 {
		t.Fatalf("code hit = %+v", found[0])
	}
	if snippet := found[5].Snippet; snippet.Text != "参考 Story-1 的 Payment API" ||
		!slices.Equal(snippet.Highlights, []searchfixture.SearchHighlight{{Start: 3, End: 10}}) {
		t.Fatalf("the snippet differs from the original text: %+v", snippet)
	}

	query := func(actor testworld.Actor, change func(*searchfixture.GlobalSearchInput)) searchfixture.SearchGroup {
		t.Helper()
		input := searchfixture.GlobalSearchInput{Query: "STORY-1", ProjectIDs: []string{project.ID}, MatchScopes: []string{"title"}}
		if change != nil {
			change(&input)
		}
		return querySearchWorkItems(t, repo, actor, input)
	}
	assertSearchItemIDs(t, query(reader, nil), 4, item(1), item(12), item(10), item(3))
	assertSearchItemIDs(t, query(admin, func(input *searchfixture.GlobalSearchInput) { input.TypeIDs = []string{"requirement"} }), 1, item(11))
	from := base.Add(11 * time.Hour)
	assertSearchItemIDs(t, query(admin, func(input *searchfixture.GlobalSearchInput) { input.UpdatedFrom = &from }), 2, item(12), item(11))
	assertSearchItemIDs(t, query(admin, func(input *searchfixture.GlobalSearchInput) { input.ProjectIDs = []string{other.ID} }), 0)
	assertSearchItemIDs(t, query(admin, func(input *searchfixture.GlobalSearchInput) { input.MatchScopes = []string{"description"} }), 2, item(4), item(1))
	assertSearchItemIDs(t, query(admin, func(input *searchfixture.GlobalSearchInput) { input.Query = "story-12" }), 1, item(12))

	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeProjectsRead}
	application, err := repo.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.CreateApplicationInput{Name: "编号搜索应用", Scopes: scopes})
	must(t, err)
	installation, err := repo.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, admin), admin.RequestID, openplatformfixture.InstallApplicationInput{ApplicationID: application.ID, Scopes: scopes})
	must(t, err)
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, installation.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	credential, err := repo.OpenPlatform.IssueApplicationToken(ctx, installation.Installation.TenantID, installation.ClientID, installation.ClientSecret, scopes)
	must(t, err)
	app, err := resolveSearchInstallation(repo, ctx, credential.AccessToken)
	must(t, err)
	assertSearchItemIDs(t, query(app, func(input *searchfixture.GlobalSearchInput) { input.MatchScopes = nil }), 5,
		item(1), item(12), item(10), item(3), item(4))

	for name, actor := range map[string]testworld.Actor{"member": reader, "application": app} {
		suggested, err := suggestSearchNative(t, repo, ctx, actor, "story-1")
		must(t, err)
		var codes []string
		for _, hit := range searchWorkItemGroup(t, suggested).Items {
			codes = append(codes, hit.DisplayCode)
		}
		if !slices.Equal(codes, []string{"STORY-1", "STORY-12", "STORY-10", "STORY-3"}) {
			t.Fatalf("%s suggestions = %v", name, codes)
		}
	}
	must(t, recordRecentSearchItemNative(repo, ctx, reader, searchfixture.RecentSearchItemRef{Kind: "work_item", ProjectID: project.ID, ID: item(12)}))
	recent, err := recentSearchItemsNative(t, repo, ctx, reader)
	must(t, err)
	if len(recent) != 1 || recent[0].DisplayCode != "STORY-12" {
		t.Fatalf("recent items = %+v", recent)
	}
}

func TestGlobalSearchFindsAttachedFileNamesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	store := attachmentfixture.Open(t, nil)
	repo := projectfixture.New(db, workitemdata.WithFileStore(store))
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reader := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	definition := projectfixture.SampleDefinition()
	definition.Fields = append(definition.Fields,
		configmodel.ProjectField{ID: "files", Key: "files", Name: "附件", Kind: "attachment"},
		configmodel.ProjectField{ID: "contracts", Key: "contracts", Name: "合同", Kind: "attachment"})
	definition.Types[0].FieldBindings = append(definition.Types[0].FieldBindings,
		configmodel.ProjectFieldBinding{FieldID: "files"}, configmodel.ProjectFieldBinding{FieldID: "contracts", ReadRoleIDs: []string{"qa"}})
	project := newSearchAcceptanceProject(t, repo, admin, "附件名搜索", definition)
	_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, reader.MemberID, "viewer")
	must(t, err)
	upload := func(name string) string {
		t.Helper()
		return uploadAPITestAttachment(t, db, store, repo, admin, project.ID, name, []byte(name)).ID
	}
	draft, final := upload("首页_设计稿 V1.PNG"), upload("首页_定稿.pdf")
	record := searchFixtureRecord(t, repo, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: "首页改版",
		Values: map[string]json.RawMessage{
			"files": attachmentFieldValue(t, draft, final), "contracts": attachmentFieldValue(t, upload("保密协议.docx")),
		}})
	query := func(actor testworld.Actor, text string, scopes ...string) searchfixture.SearchGroup {
		t.Helper()
		return querySearchWorkItems(t, repo, actor, searchfixture.GlobalSearchInput{Query: text, MatchScopes: scopes})
	}
	hits := query(reader, "设计稿 v1.png")
	assertSearchItemIDs(t, hits, 1, record.ID)
	if item := hits.Items[0]; !slices.Equal(item.MatchedScopes, []string{"description"}) || item.Snippet.Text != "首页_设计稿 V1.PNG\n首页_定稿.pdf" ||
		len(item.Snippet.Highlights) != 1 || item.Snippet.Highlights[0].Start != 3 || item.Snippet.Highlights[0].End != 13 {
		t.Fatalf("wrong excerpt for a file name: %+v", item)
	}
	assertSearchItemIDs(t, query(reader, "首页_定稿", "comment"), 0)
	assertSearchItemIDs(t, query(admin, "保密协议"), 1, record.ID)
	assertSearchItemIDs(t, query(reader, "保密协议"), 0)

	record, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, record.ID, workitemtx.UpdateRecordTxInput{
		Revision: record.Revision, Values: map[string]json.RawMessage{"files": attachmentFieldValue(t, final)},
	})
	must(t, err)
	assertSearchItemIDs(t, query(reader, "首页_设计稿"), 0)

	notes := workitemfixture.CreateRecordCommentInput{Body: "**请查看终版**", FileIDs: []string{upload("会议_纪要_终版.md")}}
	comment, err := repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, notes, "")
	must(t, err)
	hits = query(reader, "会议_纪要")
	assertSearchItemIDs(t, hits, 1, record.ID)
	if item := hits.Items[0]; !slices.Equal(item.MatchedScopes, []string{"comment"}) || item.Snippet.Text != "请查看终版\n会议_纪要_终版.md" {
		t.Fatalf("wrong excerpt for a comment file: %+v", item)
	}
	assertSearchItemIDs(t, query(reader, "请查看终版"), 1, record.ID)

	revision := lifecycleFixtureRevision(t, repo, admin, project.ID, record.ID)
	must(t, repo.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, revision))
	assertSearchItemIDs(t, query(reader, "首页_定稿"), 0)
	_, err = repo.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID,
		recycleFixtureRevision(t, repo, admin, project.ID, record.ID))
	must(t, err)
	assertSearchItemIDs(t, query(reader, "首页_定稿"), 1, record.ID)
	assertSearchItemIDs(t, query(reader, "会议_纪要"), 1, record.ID)
	assertSearchItemIDs(t, query(reader, "保密协议"), 0)

	_, err = repo.WorkItems.UpdateRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID, comment.ID,
		workitemfixture.UpdateRecordCommentInput{Revision: comment.Revision, Body: notes.Body, FileIDs: []string{}})
	must(t, err)
	assertSearchItemIDs(t, query(reader, "会议_纪要"), 0)
	assertSearchItemIDs(t, query(reader, "请查看终版"), 1, record.ID)
	_, err = db.ExecContext(ctx, `DELETE FROM search_documents WHERE (tenant_id,project_id)=($1,$2)`, admin.TenantID, project.ID)
	must(t, err)
	_, err = searchfixture.NewWriteService(db).ReindexSearch(ctx, project.ID)
	must(t, err)
	assertSearchItemIDs(t, query(reader, "首页_定稿"), 1, record.ID)
}
