package server_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestRecordRelatedViewReadOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	crossSpace := repo.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	member := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const viewID, relationID, fieldSlot = "children", "local-edge", "deliveries"
	view := configmodel.ProjectDetailRelatedView{ID: viewID, Name: "交付和缺陷", Sources: []configmodel.ProjectDetailRelatedViewSource{
		{ID: "local-a", Name: "待跟踪缺陷", RelationID: relationID, Direction: "outbound",
			Filter: &viewsmodel.RecordQueryFilter{FieldID: "relevant", Operator: "eq", Value: json.RawMessage(`true`)}},
		{ID: "local-b", Name: "已分类缺陷", RelationID: relationID, Direction: "outbound",
			Filter: &viewsmodel.RecordQueryFilter{FieldID: "priority-id", Operator: "is_set"}},
		{ID: "external", Name: "交付工作项", CrossSpaceFieldID: fieldSlot},
	}, Columns: []configmodel.ProjectRelatedViewColumn{
		{Kind: "title"}, {Kind: "project"}, {Kind: "status"},
		{Kind: "field", ID: "memo", Name: "授权备注", FieldKind: "text", Mappings: []configmodel.ProjectRelatedViewColumnMapping{{SourceID: "external", FieldKey: "peer-secret"}}},
		{Kind: "field", ID: "obsolete", Name: "错类型字段", FieldKind: "text", Mappings: []configmodel.ProjectRelatedViewColumnMapping{{SourceID: "external", FieldKey: "peer-priority"}}},
		{Kind: "field", ID: "priority", Name: "统一优先级", FieldKind: "select", Mappings: []configmodel.ProjectRelatedViewColumnMapping{
			{SourceID: "local-a", FieldID: "priority-id"}, {SourceID: "local-b", FieldID: "priority-id"}, {SourceID: "external", FieldKey: "peer-priority"},
		}},
	}}
	local := configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: "details",
				CrossSpaceFields: []crossspacemodel.ProjectCrossSpaceFieldDefinition{{ID: fieldSlot, Name: "交付字段", Contexts: []string{"detail"}}}},
			{ID: "bug", Key: "bug", Name: "缺陷", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "priority-id"}, {FieldID: "relevant"}}},
		},
		Fields: []configmodel.ProjectField{
			{ID: "priority-id", Key: "priority-key", Name: "缺陷级别", Kind: "select", Options: []configmodel.Option{{ID: "p0-local", Label: "本地 P0"}}},
			{ID: "relevant", Key: "relevant", Name: "要跟踪", Kind: "boolean"},
		},
		Relations: []configmodel.Relation{{ID: relationID, Name: "缺陷", ReverseName: "来源需求", SourceTypeID: "request", TargetTypeID: "bug"}},
		Forms: []configmodel.ProjectForm{{ID: "details", Key: "details", Name: "详情", Context: "detail", TypeID: "request",
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "tab", Name: "关系", RelatedViews: []configmodel.ProjectDetailRelatedView{view}}}},
		}},
	}
	remote := configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "交付件", Visibility: "participants", RoleIDs: []string{"reviewer"},
			FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: "priority-actual"}, {FieldID: "secret-actual", ReadRoleIDs: []string{"reviewer"}}}}},
		Roles: []configmodel.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "评审人"}},
		Fields: []configmodel.ProjectField{
			{ID: "priority-actual", Key: "peer-priority", Name: "对端交付优先级", Kind: "select", Options: []configmodel.Option{{ID: "rush-remote", Label: "对端加急"}}},
			{ID: "secret-actual", Key: "peer-secret", Name: "内部备注", Kind: "text"},
		},
	}
	makeProject := func(name string, definition configmodel.ProjectDefinition) definitionmodel.Project {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), name+"空间")
		must(t, err)
		release := publishViewFixtureTemplate(t, repo, admin, space.ID, definition)
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		_, err = repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "viewer")
		must(t, err)
		return project
	}
	localProject, peerProject := makeProject("源项目", local), makeProject("对端项目", remote)
	_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), peerProject.ID, member.MemberID, "editor")
	must(t, err)
	create := func(actor testworld.Actor, project definitionmodel.Project, kind, title, time string, fields map[string]json.RawMessage) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, repo.WorkItems, ctx, actor, project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, Values: fields}, "")
		must(t, err)
		_, err = db.ExecContext(ctx, `UPDATE records SET created_at=$1::timestamptz WHERE tenant_id=$2 AND project_id=$3 AND id=$4`, time, admin.TenantID, project.ID, item.ID)
		must(t, err)
		return item
	}
	tied, older := "2025-01-02T00:00:00Z", "2025-01-01T00:00:00Z"
	anchor := create(admin, localProject, "request", "锚点", older, nil)
	localLinked := create(admin, localProject, "bug", "两个来源的缺陷", tied, map[string]json.RawMessage{"priority-id": json.RawMessage(`"p0-local"`), "relevant": json.RawMessage(`true`)})
	localExcluded := create(admin, localProject, "bug", "筛选外缺陷", "2025-01-04T00:00:00Z", map[string]json.RawMessage{"relevant": json.RawMessage(`false`)})
	peerFields := map[string]json.RawMessage{"priority-actual": json.RawMessage(`"rush-remote"`)}
	visiblePeer := create(member, peerProject, "delivery", "可查交付", tied, peerFields)
	privatePeer := create(admin, peerProject, "delivery", "受限交付", "2025-01-04T00:00:00Z", peerFields)
	olderPeer := create(member, peerProject, "delivery", "早期交付", older, peerFields)
	for _, item := range []workitemmodel.Record{visiblePeer, privatePeer, olderPeer} {
		_, err := updateAPITestRecord(t, repo.WorkItems, ctx, admin, peerProject.ID, item.ID, workitemtx.UpdateRecordTxInput{Revision: item.Revision,
			Values: map[string]json.RawMessage{"secret-actual": json.RawMessage(`"内部加急原因"`)}})
		must(t, err)
	}
	for _, item := range []workitemmodel.Record{localLinked, localExcluded} {
		_, err := repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), localProject.ID, workitemmodel.CreateLinkInput{RelationID: relationID, SourceID: anchor.ID, TargetID: item.ID})
		must(t, err)
	}
	invitation, err := crossSpace.CreateCrossSpaceRelation(ctx, notificationCrossSpaceActor(admin), localProject.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "发布关联", ReverseName: "需求关联", Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: localProject.SpaceID, ProjectID: localProject.ID, TypeID: "request"},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: peerProject.SpaceID, ProjectID: peerProject.ID, TypeID: "delivery"},
	})
	must(t, err)
	peerRelation, err := crossSpace.AcceptCrossSpaceRelation(ctx, notificationCrossSpaceActor(admin), peerProject.SpaceID, invitation.ID, invitation.Revision)
	must(t, err)
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, notificationCrossSpaceActor(admin), localProject.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "request", FieldID: fieldSlot, RelationID: peerRelation.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}}},
	})
	must(t, err)
	for _, item := range []workitemmodel.Record{visiblePeer, privatePeer, olderPeer} {
		_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, notificationCrossSpaceActor(admin), localProject.ID, anchor.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			RelationID: peerRelation.ID, TargetProjectID: peerProject.ID, TargetRecordID: item.ID,
		})
		must(t, err)
	}
	read := func(actor testworld.Actor, cursor string, limit int) workitemfixture.RecordRelatedViewPage {
		t.Helper()
		result, err := repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, actor), localProject.ID, anchor.ID, viewID, workitemmodel.RecordPageQuery{Limit: limit, Cursor: cursor})
		must(t, err)
		return result
	}
	first := read(member, "", 1)
	second := read(member, first.NextCursor, 1)
	third := read(member, second.NextCursor, 1)
	if len(first.Items) != 1 || len(second.Items) != 1 || len(third.Items) != 1 || first.NextCursor == "" || second.NextCursor == "" || third.NextCursor != "" {
		t.Fatalf("unexpected page boundaries: %+v %+v %+v", first, second, third)
	}
	top := []string{visiblePeer.ID, localLinked.ID}
	if localProject.ID > peerProject.ID {
		top[0], top[1] = top[1], top[0]
	}
	if !reflect.DeepEqual([]string{first.Items[0].RecordID, second.Items[0].RecordID, third.Items[0].RecordID}, append(top, olderPeer.ID)) {
		t.Fatalf("unexpected global work item order: %+v %+v %+v", first.Items, second.Items, third.Items)
	}
	wantColumns, wantPositions := []string{"title", "project", "status", "priority"}, []int{0, 1, 2, 5}
	for _, page := range []workitemfixture.RecordRelatedViewPage{first, second, third} {
		if page.FormID != "details" || page.AnchorRevision != first.AnchorRevision || !page.AnchorRevision.Valid() || page.ConfigRevision != first.ConfigRevision {
			t.Fatalf("resolved detail form and anchor revisions were lost on a projected page: %+v", page)
		}
		if len(page.Columns) != len(wantColumns) {
			t.Fatalf("hidden or wrong-kind mapping column escaped: %+v", page.Columns)
		}
		for index, column := range page.Columns {
			if column.ID == "memo" || column.ID == "obsolete" {
				t.Fatalf("hidden or wrong-kind mapping column escaped: %+v", column)
			}
			if column.ID != wantColumns[index] || column.Position != wantPositions[index] {
				t.Fatalf("configured column order was lost on a projected page: %+v", page.Columns)
			}
		}
		item := page.Items[0]
		if !item.Revision.Valid() {
			t.Fatalf("related item lacks a scoped revision: %+v", item)
		}
		if item.ProjectID == localProject.ID {
			if !slices.Equal(item.SourceIDs, []string{"local-a", "local-b"}) || string(item.Values["priority"]) != `"p0-local"` || item.DisplayValues["priority"] != "本地 P0" {
				t.Fatalf("deduplicated work item lost its local source provenance or column: %+v", item)
			}
		} else if !slices.Equal(item.SourceIDs, []string{"external"}) || item.ProjectName != peerProject.Name || item.TypeName != "交付件" ||
			string(item.Values["priority"]) != `"rush-remote"` || item.DisplayValues["priority"] != "对端加急" || item.Values["memo"] != nil {
			t.Fatalf("unexpected peer projection: %+v", item)
		}
	}
	if administrator := read(admin, "", 10); len(administrator.Items) != 4 ||
		!slices.ContainsFunc(administrator.Columns, func(column workitemfixture.RecordRelatedViewColumn) bool { return column.ID == "memo" }) {
		t.Fatalf("authorized administrator did not receive the extra field and row: %+v", administrator)
	}
	_, err = repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, admin), localProject.ID, anchor.ID, viewID, workitemmodel.RecordPageQuery{Cursor: first.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	const readScope = openplatformbiz.ApplicationScopeWorkItemsRead
	credential := installViewFixtureApp(t, repo, admin, localProject, "多来源视图读取应用", "viewer", []string{readScope})
	_, err = repo.OpenPlatform.PutApplicationProjectGrant(ctx, identityTestSubject(t, admin), admin.RequestID, credential.Installation.ID, peerProject.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	must(t, err)
	app := issueViewFixtureApp(t, repo, credential, []string{readScope})
	if appPage := read(app, "", 10); len(appPage.Items) != 1 || appPage.Items[0].RecordID != localLinked.ID ||
		!slices.Equal(appPage.Items[0].SourceIDs, []string{"local-a", "local-b"}) {
		t.Fatalf("read-only application obtained a participant row or lost a public row: %+v", appPage)
	}
	peerDraft, err := viewFixtureCurrentDefinition(ctx, repo, definitionActorForAPITest(t, admin), peerProject.ID)
	must(t, err)
	peerDraft.Fields[0].Name = "交付优先级新版本"
	peerRelease := publishViewFixtureTemplate(t, repo, admin, peerProject.SpaceID, peerDraft)
	_, err = publishViewFixtureTemplateToProject(t, ctx, repo, admin, peerProject.ID, peerRelease)
	must(t, err)
	_, err = repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, member), localProject.ID, anchor.ID, viewID, workitemmodel.RecordPageQuery{Cursor: first.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	reloaded := read(member, "", 1)
	must(t, repo.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), peerProject.ID, member.MemberID))
	_, err = repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, member), localProject.ID, anchor.ID, viewID, workitemmodel.RecordPageQuery{Cursor: reloaded.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	if after := read(member, "", 10); len(after.Items) != 1 || after.Items[0].RecordID != localLinked.ID {
		t.Fatalf("refresh after revocation exposed peer rows: %+v", after)
	}
}
