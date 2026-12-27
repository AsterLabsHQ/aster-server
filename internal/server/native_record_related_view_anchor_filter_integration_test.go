package server_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	crossspacemodel "github.com/AsterLabsHQ/aster-server/internal/biz/crossspace/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestRelatedViewAnchorFilterOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openViewIntegrationDB(t, ctx)
	repo := projectfixture.New(db)
	crossSpace := repo.CrossSpace
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	reviewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	editor := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group, err := repo.Identity.CreateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantPermissionGroupInput{
		Name: "可读取锚点筛选值", MemberIDs: []string{reviewer.MemberID},
	})
	must(t, err)
	const viewID, formID, relationID, slotID = "team-view", "detail", "local-team", "remote-team"
	const anchorField, localField, peerField, portableKey = "anchor-team", "local-team-code", "remote-team-code", "team-code"
	const localFlag, peerFlag, flagKey = "local-public", "remote-public", "is-public"
	const alpha, beta = "classified-anchor-alpha", "classified-anchor-beta"
	localDynamic := viewsmodel.RecordQueryFilter{FieldID: localField, Operator: "eq", AnchorFieldID: anchorField}
	remoteDynamic := crossspacemodel.CrossSpaceRelatedViewFilter{FieldKey: portableKey, FieldKind: "text", Operator: "eq", AnchorFieldID: anchorField}
	view := configmodel.ProjectDetailRelatedView{ID: viewID, Name: "按当前工作项团队筛选", Columns: []configmodel.ProjectRelatedViewColumn{{Kind: "title"}},
		Sources: []configmodel.ProjectDetailRelatedViewSource{
			{ID: "local-all", Name: "项目内且", RelationID: relationID, Direction: "outbound", Filter: &viewsmodel.RecordQueryFilter{All: []viewsmodel.RecordQueryFilter{
				localDynamic, {FieldID: localFlag, Operator: "eq", Value: json.RawMessage(`false`)},
			}}},
			{ID: "local-any", Name: "项目内或", RelationID: relationID, Direction: "outbound", Filter: &viewsmodel.RecordQueryFilter{Any: []viewsmodel.RecordQueryFilter{
				localDynamic, {FieldID: localFlag, Operator: "eq", Value: json.RawMessage(`true`)},
			}}},
			{ID: "local-anchor-only", Name: "仅当前字段", RelationID: relationID, Direction: "outbound", Filter: &localDynamic},
			{ID: "remote-all", Name: "跨空间且", CrossSpaceFieldID: slotID, CrossSpaceFilter: &crossspacemodel.CrossSpaceRelatedViewFilter{All: []crossspacemodel.CrossSpaceRelatedViewFilter{
				remoteDynamic, {FieldKey: flagKey, FieldKind: "boolean", Operator: "eq", Value: json.RawMessage(`false`)},
			}}},
			{ID: "remote-any", Name: "跨空间或", CrossSpaceFieldID: slotID, CrossSpaceFilter: &crossspacemodel.CrossSpaceRelatedViewFilter{Any: []crossspacemodel.CrossSpaceRelatedViewFilter{
				remoteDynamic, {FieldKey: flagKey, FieldKind: "boolean", Operator: "eq", Value: json.RawMessage(`true`)},
			}}},
		},
	}
	createProject := func(name string, config configmodel.ProjectDefinition) definitionmodel.Project {
		t.Helper()
		space, err := repo.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), name+"空间")
		must(t, err)
		release := publishViewFixtureTemplate(t, repo, admin, space.ID, config)
		project, err := createViewFixtureProjectFromTemplate(ctx, repo, definitionActorForAPITest(t, admin), configmodel.CreateProjectInput{Name: name, SpaceID: space.ID}, release)
		must(t, err)
		for _, actor := range []testworld.Actor{reviewer, editor} {
			_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, actor.MemberID, "editor")
			must(t, err)
		}
		return project
	}
	left := createProject("当前工作项", configmodel.ProjectDefinition{Revision: 1,
		Types: []configmodel.ProjectWorkItemType{{ID: "request", Key: "request", Name: "需求", DetailFormID: formID,
			FieldBindings:    []configmodel.ProjectFieldBinding{{FieldID: anchorField, ReadGroupIDs: []string{group.ID}}},
			CrossSpaceFields: []crossspacemodel.ProjectCrossSpaceFieldDefinition{{ID: slotID, Name: "跨空间交付", Contexts: []string{"detail"}}}},
			{ID: "delivery", Key: "delivery", Name: "交付", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: localField}, {FieldID: localFlag}}}},
		Fields: []configmodel.ProjectField{{ID: anchorField, Key: anchorField, Name: "内部团队代码", Kind: "text"},
			{ID: localField, Key: portableKey, Name: "交付团队", Kind: "text"}, {ID: localFlag, Key: flagKey, Name: "公开", Kind: "boolean"}},
		Relations: []configmodel.Relation{{ID: relationID, Name: "本地交付", ReverseName: "需求", SourceTypeID: "request", TargetTypeID: "delivery"}},
		Forms: []configmodel.ProjectForm{{ID: formID, Key: formID, TypeID: "request", Name: "详情", Context: "detail",
			DetailLayout: &configmodel.ProjectDetailLayout{Tabs: []configmodel.ProjectDetailLayoutTab{{ID: "links", Name: "交付", RelatedViews: []configmodel.ProjectDetailRelatedView{view}}}}}},
	})
	right := createProject("对端工作项", configmodel.ProjectDefinition{Revision: 1,
		Types:  []configmodel.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "对端交付", FieldBindings: []configmodel.ProjectFieldBinding{{FieldID: peerField}, {FieldID: peerFlag}}}},
		Fields: []configmodel.ProjectField{{ID: peerField, Key: portableKey, Name: "对端团队", Kind: "text"}, {ID: peerFlag, Key: flagKey, Name: "公开", Kind: "boolean"}},
	})
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, notificationCrossSpaceActor(admin), left.SpaceID, crossspacemodel.CreateCrossSpaceRelationInput{
		Name: "跨空间交付", ReverseName: "需求", Source: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: left.SpaceID, ProjectID: left.ID, TypeID: "request"},
		Target: crossspacemodel.CrossSpaceRelationEndpoint{SpaceID: right.SpaceID, ProjectID: right.ID, TypeID: "delivery"},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, notificationCrossSpaceActor(admin), right.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, notificationCrossSpaceActor(admin), left.ID, crossspacemodel.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []crossspacemodel.ProjectCrossSpaceFieldBinding{{TypeID: "request", FieldID: slotID, RelationID: relation.ID, CandidateScope: &crossspacemodel.CrossSpaceCandidateScope{}}},
	})
	must(t, err)
	create := func(projectID, kind, title string, values map[string]json.RawMessage) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, projectID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title, Values: values}, "")
		must(t, err)
		return record
	}
	stringValue := func(value string) json.RawMessage {
		raw, err := json.Marshal(value)
		must(t, err)
		return raw
	}
	anchor := create(left.ID, "request", "按授权字段过滤", map[string]json.RawMessage{anchorField: stringValue(alpha)})
	unset := create(left.ID, "request", "未填写筛选字段", nil)
	type peers struct{ old, other, shared, candidateA, candidateB, next workitemmodel.Record }
	seed := func(projectID, field, flag string) peers {
		peer := func(title, code, public string) workitemmodel.Record {
			return create(projectID, "delivery", title, map[string]json.RawMessage{field: stringValue(code), flag: json.RawMessage(public)})
		}
		return peers{peer("当前团队已关联", alpha, "false"), peer("后来团队已关联", beta, "false"), peer("公开交付", "shared", "true"),
			peer("当前团队候选 A", alpha, "false"), peer("当前团队候选 B", alpha, "false"), peer("后来团队候选", beta, "false")}
	}
	local, remote := seed(left.ID, localField, localFlag), seed(right.ID, peerField, peerFlag)
	for _, source := range []workitemmodel.Record{anchor, unset} {
		for _, target := range []workitemmodel.Record{local.old, local.other, local.shared} {
			_, err := repo.WorkItems.CreateLink(ctx, workItemActorForAPITest(t, admin), left.ID, workitemmodel.CreateLinkInput{RelationID: relationID, SourceID: source.ID, TargetID: target.ID})
			must(t, err)
		}
		for _, target := range []workitemmodel.Record{remote.old, remote.other, remote.shared} {
			_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, notificationCrossSpaceActor(admin), left.ID, source.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
				RelationID: relation.ID, TargetProjectID: right.ID, TargetRecordID: target.ID,
			})
			must(t, err)
		}
	}
	assertIDs := func(actual []string, expected ...string) {
		t.Helper()
		if !slices.Equal(slices.Sorted(slices.Values(actual)), slices.Sorted(slices.Values(expected))) {
			t.Fatalf("unexpected related work items: got %v, want %v", actual, expected)
		}
	}
	read := func(actor testworld.Actor, anchorID string, page workitemmodel.RecordPageQuery) workitemfixture.RecordRelatedViewPage {
		t.Helper()
		view, err := repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, actor), left.ID, anchorID, viewID, page)
		must(t, err)
		return view
	}
	rows := func(page workitemfixture.RecordRelatedViewPage) []string {
		var ids []string
		for _, row := range page.Items {
			ids = append(ids, row.RecordID)
		}
		return ids
	}
	assertIDs(rows(read(reviewer, anchor.ID, workitemmodel.RecordPageQuery{})), local.old.ID, remote.old.ID, local.shared.ID, remote.shared.ID)
	assertIDs(rows(read(editor, anchor.ID, workitemmodel.RecordPageQuery{})), local.shared.ID, remote.shared.ID)
	assertIDs(rows(read(reviewer, unset.ID, workitemmodel.RecordPageQuery{})), local.shared.ID, remote.shared.ID)
	form, err := repo.WorkItems.RecordDetailForm(ctx, workItemActorForAPITest(t, editor), left.ID, anchor.ID)
	must(t, err)
	data, err := json.Marshal(form)
	must(t, err)
	for _, masked := range []string{"anchorFieldId", anchorField, alpha} {
		if bytes.Contains(data, []byte(masked)) {
			t.Fatalf("runtime form exposed %q", masked)
		}
	}

	localQuery := workitemfixture.RecordLinkCandidateQuery{ViewID: viewID, SourceID: "local-all", Limit: 1}
	crossQuery := crossspacemodel.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: "remote-all", Limit: 1}
	localPage, err := repo.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, reviewer), left.ID, anchor.ID, localQuery)
	must(t, err)
	crossPage, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, notificationCrossSpaceActor(reviewer), left.ID, anchor.ID, crossQuery)
	must(t, err)
	mergedPage := read(reviewer, anchor.ID, workitemmodel.RecordPageQuery{Limit: 1})
	linkQuery := workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: "local-any", Limit: 1}
	linkPage, err := repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, reviewer), left.ID, anchor.ID, linkQuery)
	must(t, err)
	if localPage.NextCursor == "" || crossPage.NextCursor == "" || mergedPage.NextCursor == "" || linkPage.NextCursor == "" || crossPage.ViewGuard == nil {
		t.Fatalf("missing authorized candidate/read continuation or write guard: %+v / %+v / %+v / %+v", localPage, crossPage, mergedPage, linkPage)
	}
	assertIDs([]string{localPage.Items[0].ID}, local.candidateB.ID)
	if crossPage.Items[0].ID != remote.candidateA.ID && crossPage.Items[0].ID != remote.candidateB.ID {
		t.Fatalf("unexpected first cross-space candidate: %+v", crossPage.Items)
	}
	deniedLocal, err := repo.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, editor), left.ID, anchor.ID, localQuery)
	must(t, err)
	deniedCross, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, notificationCrossSpaceActor(editor), left.ID, anchor.ID, crossQuery)
	must(t, err)
	if len(deniedLocal.Items) != 0 || len(deniedCross.Items) != 0 || deniedCross.ViewGuard == nil {
		t.Fatalf("a candidate matched without readable anchor data: %+v / %+v", deniedLocal, deniedCross)
	}
	localGuard := workitemfixture.RecordLinkViewAttachGuard{ViewID: viewID, SourceID: localQuery.SourceID, ExpectedConfigRevision: localPage.ConfigRevision,
		ExpectedFormID: localPage.FormID, ExpectedAnchorRevision: localPage.AnchorRevision}
	preview, err := repo.WorkItems.PreviewLocalRelatedViewAttach(ctx, workItemActorForAPITest(t, reviewer), left.ID, anchor.ID, localGuard, []string{local.candidateA.ID})
	must(t, err)
	if len(preview.Items) != 1 || len(preview.Items[0].Changes) != 0 {
		t.Fatalf("matching candidate needed adjustments: %+v", preview)
	}
	deniedGuard := localGuard
	deniedGuard.ExpectedAnchorRevision = deniedLocal.AnchorRevision
	_, err = repo.WorkItems.BatchCreateRecordLinksFromView(ctx, workItemActorForAPITest(t, editor), left.ID, anchor.ID, deniedGuard, []string{local.candidateA.ID})
	requireDomainError(t, err, http.StatusConflict, "record_link_view_filter_mismatch")
	unavailableGuard := deniedGuard
	unavailableGuard.SourceID = "local-anchor-only"
	_, err = repo.WorkItems.BatchCreateRecordLinksFromView(ctx, workItemActorForAPITest(t, editor), left.ID, anchor.ID, unavailableGuard, []string{local.candidateA.ID})
	requireDomainError(t, err, http.StatusConflict, "record_link_view_filter_mismatch")
	crossWrite := func(actor testworld.Actor, guard *crossspacemodel.CrossSpaceRelatedViewGuard, target string) error {
		_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, notificationCrossSpaceActor(actor), left.ID, anchor.ID, crossspacemodel.CreateCrossSpaceRecordLinkInput{
			TargetProjectID: right.ID, TargetRecordID: target, View: guard,
		})
		return err
	}
	requireDomainError(t, crossWrite(editor, deniedCross.ViewGuard, remote.candidateA.ID), http.StatusConflict, "cross_space_related_view_filter_mismatch")
	_, err = updateAPITestRecord(t, repo.WorkItems, ctx, admin, left.ID, anchor.ID, workitemtx.UpdateRecordTxInput{Revision: anchor.Revision,
		Values: map[string]json.RawMessage{anchorField: stringValue(beta)}})
	must(t, err)
	_, err = repo.WorkItems.ConfirmLocalRelatedViewAttach(ctx, workItemActorForAPITest(t, reviewer), left.ID, anchor.ID, localGuard, []string{local.candidateA.ID}, preview.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_record_link_view")
	requireDomainError(t, crossWrite(reviewer, crossPage.ViewGuard, remote.candidateA.ID), http.StatusConflict, "stale_cross_space_view")
	localQuery.Cursor, crossQuery.Cursor, linkQuery.Cursor = localPage.NextCursor, crossPage.NextCursor, linkPage.NextCursor
	_, err = repo.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, reviewer), left.ID, anchor.ID, localQuery)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, notificationCrossSpaceActor(reviewer), left.ID, anchor.ID, crossQuery)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = repo.WorkItems.ListRecordLinks(ctx, workItemActorForAPITest(t, reviewer), left.ID, anchor.ID, linkQuery)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	_, err = repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, reviewer), left.ID, anchor.ID, viewID, workitemmodel.RecordPageQuery{Cursor: mergedPage.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")

	localQuery.Cursor, crossQuery.Cursor = "", ""
	localPage, err = repo.WorkItems.ListRecordLinkCandidates(ctx, workItemActorForAPITest(t, reviewer), left.ID, anchor.ID, localQuery)
	must(t, err)
	crossPage, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, notificationCrossSpaceActor(reviewer), left.ID, anchor.ID, crossQuery)
	must(t, err)
	if len(localPage.Items) != 1 || localPage.Items[0].ID != local.next.ID || len(crossPage.Items) != 1 || crossPage.Items[0].ID != remote.next.ID || crossPage.ViewGuard == nil {
		t.Fatalf("candidate scope did not reflect the changed anchor field: %+v / %+v", localPage, crossPage)
	}
	localGuard.ExpectedAnchorRevision = localPage.AnchorRevision
	_, err = repo.WorkItems.BatchCreateRecordLinksFromView(ctx, workItemActorForAPITest(t, reviewer), left.ID, anchor.ID, localGuard, []string{local.next.ID})
	must(t, err)
	must(t, crossWrite(reviewer, crossPage.ViewGuard, remote.next.ID))
	localOptions, err := repo.WorkItems.LocalRelatedViewCreateOptions(ctx, workItemActorForAPITest(t, reviewer), left.ID, anchor.ID, viewID, localQuery.SourceID)
	must(t, err)
	crossOptions, err := crossSpace.ListCrossSpaceRelatedViewCreateOptions(ctx, notificationCrossSpaceActor(reviewer), left.ID, anchor.ID,
		crossspacemodel.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: crossQuery.SourceID})
	must(t, err)
	if crossOptions.Guard == nil || len(crossOptions.Items) != 1 || crossOptions.Items[0].ProjectID != right.ID {
		t.Fatalf("missing the authorized cross-space creation target: %+v", crossOptions)
	}
	peer := crossOptions.Items[0]
	const createKey = "anchor-filter-inline-create"
	counts := func() [5]int {
		t.Helper()
		var result [5]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM records WHERE tenant_id = $1 AND project_id IN ($2,$3)),
			(SELECT count(*) FROM record_links WHERE (tenant_id,project_id,relation_id) = ($1,$2,$4)),
			(SELECT count(*) FROM cross_space_record_links WHERE (tenant_id,relation_id) = ($1,$5)),
			(SELECT count(*) FROM event_outbox WHERE tenant_id = $1 AND project_id IN ($2,$3)),
			(SELECT count(*) FROM idempotency_keys WHERE tenant_id = $1 AND project_id IN ($2,$3) AND key = $6)`,
			admin.TenantID, left.ID, right.ID, relationID, relation.ID, createKey).
			Scan(&result[0], &result[1], &result[2], &result[3], &result[4]))
		return result
	}
	localCreate := func(value string) (workitemmodel.Record, error) {
		return createAPITestRecord(t, repo.WorkItems, ctx, reviewer, left.ID, workitemmodel.CreateWorkItemInput{
			TypeID: localOptions.TypeID, Title: "关联视图内新建同项目交付",
			Values:                 map[string]json.RawMessage{localField: stringValue(value), localFlag: json.RawMessage(`false`)},
			ExpectedConfigRevision: &localOptions.ExpectedConfigRevision,
			InitialLinks:           []workitemmodel.CreateRecordInitialLink{localOptions.InitialLink},
		}, createKey)
	}
	crossCreate := func(value string) (workitemmodel.Record, error) {
		return createAPITestRecord(t, repo.WorkItems, ctx, reviewer, right.ID, workitemmodel.CreateWorkItemInput{
			TypeID: peer.TypeID, Title: "关联视图内新建跨空间交付",
			Values:                                  map[string]json.RawMessage{peerField: stringValue(value), peerFlag: json.RawMessage(`false`)},
			ExpectedConfigRevision:                  &peer.ConfigRevision,
			ExpectedCrossSpaceFieldBindingsRevision: &peer.CrossSpaceFieldBindingsRevision,
			CrossSpaceRelatedView: &crossspacemodel.CreateRecordCrossSpaceRelatedView{
				AnchorProjectID: left.ID, AnchorRecordID: anchor.ID, CrossSpaceRelatedViewGuard: *crossOptions.Guard,
			},
		}, createKey)
	}
	beforeCreate := counts()
	_, err = localCreate(alpha)
	requireDomainError(t, err, http.StatusConflict, "record_link_view_filter_mismatch")
	_, err = crossCreate(alpha)
	requireDomainError(t, err, http.StatusConflict, "cross_space_related_view_filter_mismatch")
	if after := counts(); after != beforeCreate {
		t.Fatalf("rejected guarded creates changed records, links, events or receipts: before %v, after %v", beforeCreate, after)
	}
	createdLocal, err := localCreate(beta)
	must(t, err)
	createdCross, err := crossCreate(beta)
	must(t, err)
	assertIDs(rows(read(reviewer, anchor.ID, workitemmodel.RecordPageQuery{})),
		local.other.ID, remote.other.ID, local.next.ID, remote.next.ID, local.shared.ID, remote.shared.ID, createdLocal.ID, createdCross.ID)
	beforeRevoke := read(reviewer, anchor.ID, workitemmodel.RecordPageQuery{Limit: 1})
	if beforeRevoke.NextCursor == "" {
		t.Fatal("missing cursor before permission-group revocation")
	}
	_, err = repo.Identity.UpdateTenantPermissionGroup(ctx, identityTestSubject(t, admin), admin.RequestID, group.ID, identitybiz.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{},
	})
	must(t, err)
	_, err = repo.WorkItems.ReadRecordRelatedView(ctx, workItemActorForAPITest(t, reviewer), left.ID, anchor.ID, viewID, workitemmodel.RecordPageQuery{Cursor: beforeRevoke.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	assertIDs(rows(read(reviewer, anchor.ID, workitemmodel.RecordPageQuery{})), local.shared.ID, remote.shared.ID)
}
