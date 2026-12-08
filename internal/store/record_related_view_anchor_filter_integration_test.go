package store_test

import (
	"bytes"
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestRelatedViewAnchorFilterOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.AttachCrossSpaceForTest(newDefinitionTestStore(db))
	crossSpace := store.CrossSpaceServiceForTest(repo)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reviewer := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	group, err := identityServiceForTest(repo).CreateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, store.CreateTenantPermissionGroupInput{
		Name: "可读取锚点筛选值", MemberIDs: []string{reviewer.MemberID},
	})
	must(t, err)
	const viewID, formID, relationID, slotID = "team-view", "detail", "local-team", "remote-team"
	const anchorField, localField, peerField, portableKey = "anchor-team", "local-team-code", "remote-team-code", "team-code"
	const localFlag, peerFlag, flagKey = "local-public", "remote-public", "is-public"
	const alpha, beta = "classified-anchor-alpha", "classified-anchor-beta"
	localDynamic := store.RecordQueryFilter{FieldID: localField, Operator: "eq", AnchorFieldID: anchorField}
	remoteDynamic := store.CrossSpaceRelatedViewFilter{FieldKey: portableKey, FieldKind: "text", Operator: "eq", AnchorFieldID: anchorField}
	view := store.ProjectDetailRelatedView{ID: viewID, Name: "按当前工作项团队筛选", Columns: []store.ProjectRelatedViewColumn{{Kind: "title"}},
		Sources: []store.ProjectDetailRelatedViewSource{
			{ID: "local-all", Name: "项目内且", RelationID: relationID, Direction: "outbound", Filter: &store.RecordQueryFilter{All: []store.RecordQueryFilter{
				localDynamic, {FieldID: localFlag, Operator: "eq", Value: json.RawMessage(`false`)},
			}}},
			{ID: "local-any", Name: "项目内或", RelationID: relationID, Direction: "outbound", Filter: &store.RecordQueryFilter{Any: []store.RecordQueryFilter{
				localDynamic, {FieldID: localFlag, Operator: "eq", Value: json.RawMessage(`true`)},
			}}},
			{ID: "local-anchor-only", Name: "仅当前字段", RelationID: relationID, Direction: "outbound", Filter: &localDynamic},
			{ID: "remote-all", Name: "跨空间且", CrossSpaceFieldID: slotID, CrossSpaceFilter: &store.CrossSpaceRelatedViewFilter{All: []store.CrossSpaceRelatedViewFilter{
				remoteDynamic, {FieldKey: flagKey, FieldKind: "boolean", Operator: "eq", Value: json.RawMessage(`false`)},
			}}},
			{ID: "remote-any", Name: "跨空间或", CrossSpaceFieldID: slotID, CrossSpaceFilter: &store.CrossSpaceRelatedViewFilter{Any: []store.CrossSpaceRelatedViewFilter{
				remoteDynamic, {FieldKey: flagKey, FieldKind: "boolean", Operator: "eq", Value: json.RawMessage(`true`)},
			}}},
		},
	}
	createProject := func(name string, config store.ProjectDefinition) store.Project {
		t.Helper()
		space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), name+"空间")
		must(t, err)
		release := publishDefinitionFixture(t, repo, admin, space.ID, config)
		project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: name, SpaceID: space.ID}, release.Revision)
		must(t, err)
		for _, actor := range []store.Principal{reviewer, editor} {
			_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, actor.MemberID, "editor")
			must(t, err)
		}
		return project
	}
	left := createProject("当前工作项", store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{{ID: "request", Key: "request", Name: "需求", DetailFormID: formID,
			FieldBindings:    []store.ProjectFieldBinding{{FieldID: anchorField, ReadGroupIDs: []string{group.ID}}},
			CrossSpaceFields: []store.ProjectCrossSpaceFieldDefinition{{ID: slotID, Name: "跨空间交付", Contexts: []string{"detail"}}}},
			{ID: "delivery", Key: "delivery", Name: "交付", FieldBindings: []store.ProjectFieldBinding{{FieldID: localField}, {FieldID: localFlag}}}},
		Fields: []store.ProjectField{{ID: anchorField, Key: anchorField, Name: "内部团队代码", Kind: "text"},
			{ID: localField, Key: portableKey, Name: "交付团队", Kind: "text"}, {ID: localFlag, Key: flagKey, Name: "公开", Kind: "boolean"}},
		Relations: []store.Relation{{ID: relationID, Name: "本地交付", ReverseName: "需求", SourceTypeID: "request", TargetTypeID: "delivery"}},
		Forms: []store.ProjectForm{{ID: formID, Key: formID, TypeID: "request", Name: "详情", Context: "detail",
			DetailLayout: &store.ProjectDetailLayout{Tabs: []store.ProjectDetailLayoutTab{{ID: "links", Name: "交付", RelatedViews: []store.ProjectDetailRelatedView{view}}}}}},
	})
	right := createProject("对端工作项", store.ProjectDefinition{Revision: 1,
		Types:  []store.ProjectWorkItemType{{ID: "delivery", Key: "delivery", Name: "对端交付", FieldBindings: []store.ProjectFieldBinding{{FieldID: peerField}, {FieldID: peerFlag}}}},
		Fields: []store.ProjectField{{ID: peerField, Key: portableKey, Name: "对端团队", Kind: "text"}, {ID: peerFlag, Key: flagKey, Name: "公开", Kind: "boolean"}},
	})
	relation, err := crossSpace.CreateCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), left.SpaceID, store.CreateCrossSpaceRelationInput{
		Name: "跨空间交付", ReverseName: "需求", Source: store.CrossSpaceRelationEndpoint{SpaceID: left.SpaceID, ProjectID: left.ID, TypeID: "request"},
		Target: store.CrossSpaceRelationEndpoint{SpaceID: right.SpaceID, ProjectID: right.ID, TypeID: "delivery"},
	})
	must(t, err)
	relation, err = crossSpace.AcceptCrossSpaceRelation(ctx, store.CrossSpaceActorForTest(admin), right.SpaceID, relation.ID, relation.Revision)
	must(t, err)
	_, err = crossSpace.ReplaceProjectCrossSpaceFieldBindings(ctx, store.CrossSpaceActorForTest(admin), left.ID, store.ReplaceProjectCrossSpaceFieldBindingsInput{
		Bindings: []store.ProjectCrossSpaceFieldBinding{{TypeID: "request", FieldID: slotID, RelationID: relation.ID}},
	})
	must(t, err)
	create := func(projectID, kind, title string, values map[string]json.RawMessage) store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, projectID, store.CreateRecordInput{TypeID: kind, Title: title, Values: values}, "")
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
	type peers struct{ old, other, shared, candidateA, candidateB, next store.Record }
	seed := func(projectID, field, flag string) peers {
		peer := func(title, code, public string) store.Record {
			return create(projectID, "delivery", title, map[string]json.RawMessage{field: stringValue(code), flag: json.RawMessage(public)})
		}
		return peers{peer("当前团队已关联", alpha, "false"), peer("后来团队已关联", beta, "false"), peer("公开交付", "shared", "true"),
			peer("当前团队候选 A", alpha, "false"), peer("当前团队候选 B", alpha, "false"), peer("后来团队候选", beta, "false")}
	}
	local, remote := seed(left.ID, localField, localFlag), seed(right.ID, peerField, peerFlag)
	for _, source := range []store.Record{anchor, unset} {
		for _, target := range []store.Record{local.old, local.other, local.shared} {
			_, err := workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), left.ID, store.CreateLinkInput{RelationID: relationID, SourceID: source.ID, TargetID: target.ID})
			must(t, err)
		}
		for _, target := range []store.Record{remote.old, remote.other, remote.shared} {
			_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(admin), left.ID, source.ID, store.CreateCrossSpaceRecordLinkInput{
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
	read := func(actor store.Principal, anchorID string, page store.RecordPageQuery) workitemfixture.RecordRelatedViewPage {
		t.Helper()
		view, err := workItemServiceForTest(repo).ReadRecordRelatedView(ctx, workItemActorForTest(actor), left.ID, anchorID, viewID, page)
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
	assertIDs(rows(read(reviewer, anchor.ID, store.RecordPageQuery{})), local.old.ID, remote.old.ID, local.shared.ID, remote.shared.ID)
	assertIDs(rows(read(editor, anchor.ID, store.RecordPageQuery{})), local.shared.ID, remote.shared.ID)
	assertIDs(rows(read(reviewer, unset.ID, store.RecordPageQuery{})), local.shared.ID, remote.shared.ID)
	form, err := readWorkItemRecordDetailForm(repo, ctx, editor, left.ID, anchor.ID)
	must(t, err)
	data, err := json.Marshal(form)
	must(t, err)
	for _, masked := range []string{"anchorFieldId", anchorField, alpha} {
		if bytes.Contains(data, []byte(masked)) {
			t.Fatalf("runtime form exposed %q", masked)
		}
	}

	localQuery := workitemfixture.RecordLinkCandidateQuery{ViewID: viewID, SourceID: "local-all", Limit: 1}
	crossQuery := store.CrossSpaceCandidateQueryInput{ViewID: viewID, SourceID: "remote-all", Limit: 1}
	localPage, err := workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(reviewer), left.ID, anchor.ID, localQuery)
	must(t, err)
	crossPage, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(reviewer), left.ID, anchor.ID, crossQuery)
	must(t, err)
	mergedPage := read(reviewer, anchor.ID, store.RecordPageQuery{Limit: 1})
	linkQuery := workitemfixture.RecordLinkQueryInput{ViewID: viewID, SourceID: "local-any", Limit: 1}
	linkPage, err := workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(reviewer), left.ID, anchor.ID, linkQuery)
	must(t, err)
	if localPage.NextCursor == "" || crossPage.NextCursor == "" || mergedPage.NextCursor == "" || linkPage.NextCursor == "" || crossPage.ViewGuard == nil {
		t.Fatalf("missing authorized candidate/read continuation or write guard: %+v / %+v / %+v / %+v", localPage, crossPage, mergedPage, linkPage)
	}
	assertIDs([]string{localPage.Items[0].ID}, local.candidateB.ID)
	if crossPage.Items[0].ID != remote.candidateA.ID && crossPage.Items[0].ID != remote.candidateB.ID {
		t.Fatalf("unexpected first cross-space candidate: %+v", crossPage.Items)
	}
	deniedLocal, err := workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(editor), left.ID, anchor.ID, localQuery)
	must(t, err)
	deniedCross, err := crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(editor), left.ID, anchor.ID, crossQuery)
	must(t, err)
	if len(deniedLocal.Items) != 0 || len(deniedCross.Items) != 0 || deniedCross.ViewGuard == nil {
		t.Fatalf("a candidate matched without readable anchor data: %+v / %+v", deniedLocal, deniedCross)
	}
	localGuard := workitemfixture.RecordLinkViewAttachGuard{ViewID: viewID, SourceID: localQuery.SourceID, ExpectedConfigRevision: localPage.ConfigRevision,
		ExpectedFormID: localPage.FormID, ExpectedAnchorRevision: localPage.AnchorRevision}
	preview, err := workItemServiceForTest(repo).PreviewLocalRelatedViewAttach(ctx, workItemActorForTest(reviewer), left.ID, anchor.ID, localGuard, []string{local.candidateA.ID})
	must(t, err)
	if len(preview.Items) != 1 || len(preview.Items[0].Changes) != 0 {
		t.Fatalf("matching candidate needed adjustments: %+v", preview)
	}
	deniedGuard := localGuard
	deniedGuard.ExpectedAnchorRevision = deniedLocal.AnchorRevision
	_, err = workItemServiceForTest(repo).BatchCreateRecordLinksFromView(ctx, workItemActorForTest(editor), left.ID, anchor.ID, deniedGuard, []string{local.candidateA.ID})
	requireDomainError(t, err, http.StatusConflict, "record_link_view_filter_mismatch")
	unavailableGuard := deniedGuard
	unavailableGuard.SourceID = "local-anchor-only"
	_, err = workItemServiceForTest(repo).BatchCreateRecordLinksFromView(ctx, workItemActorForTest(editor), left.ID, anchor.ID, unavailableGuard, []string{local.candidateA.ID})
	requireDomainError(t, err, http.StatusConflict, "record_link_view_filter_mismatch")
	crossWrite := func(actor store.Principal, guard *store.CrossSpaceRelatedViewGuard, target string) error {
		_, err := crossSpace.CreateCrossSpaceRecordLink(ctx, store.CrossSpaceActorForTest(actor), left.ID, anchor.ID, store.CreateCrossSpaceRecordLinkInput{
			TargetProjectID: right.ID, TargetRecordID: target, View: guard,
		})
		return err
	}
	requireDomainError(t, crossWrite(editor, deniedCross.ViewGuard, remote.candidateA.ID), http.StatusConflict, "cross_space_related_view_filter_mismatch")
	_, err = updateRecordForTest(repo, ctx, admin, left.ID, anchor.ID, store.UpdateRecordInput{Revision: anchor.Revision,
		Values: map[string]json.RawMessage{anchorField: stringValue(beta)}})
	must(t, err)
	_, err = workItemServiceForTest(repo).ConfirmLocalRelatedViewAttach(ctx, workItemActorForTest(reviewer), left.ID, anchor.ID, localGuard, []string{local.candidateA.ID}, preview.PreviewHash)
	requireDomainError(t, err, http.StatusConflict, "stale_record_link_view")
	requireDomainError(t, crossWrite(reviewer, crossPage.ViewGuard, remote.candidateA.ID), http.StatusConflict, "stale_cross_space_view")
	localQuery.Cursor, crossQuery.Cursor, linkQuery.Cursor = localPage.NextCursor, crossPage.NextCursor, linkPage.NextCursor
	_, err = workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(reviewer), left.ID, anchor.ID, localQuery)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(reviewer), left.ID, anchor.ID, crossQuery)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = workItemServiceForTest(repo).ListRecordLinks(ctx, workItemActorForTest(reviewer), left.ID, anchor.ID, linkQuery)
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	_, err = workItemServiceForTest(repo).ReadRecordRelatedView(ctx, workItemActorForTest(reviewer), left.ID, anchor.ID, viewID, store.RecordPageQuery{Cursor: mergedPage.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")

	localQuery.Cursor, crossQuery.Cursor = "", ""
	localPage, err = workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(reviewer), left.ID, anchor.ID, localQuery)
	must(t, err)
	crossPage, err = crossSpace.ListCrossSpaceLinkCandidates(ctx, store.CrossSpaceActorForTest(reviewer), left.ID, anchor.ID, crossQuery)
	must(t, err)
	if len(localPage.Items) != 1 || localPage.Items[0].ID != local.next.ID || len(crossPage.Items) != 1 || crossPage.Items[0].ID != remote.next.ID || crossPage.ViewGuard == nil {
		t.Fatalf("candidate scope did not reflect the changed anchor field: %+v / %+v", localPage, crossPage)
	}
	localGuard.ExpectedAnchorRevision = localPage.AnchorRevision
	_, err = workItemServiceForTest(repo).BatchCreateRecordLinksFromView(ctx, workItemActorForTest(reviewer), left.ID, anchor.ID, localGuard, []string{local.next.ID})
	must(t, err)
	must(t, crossWrite(reviewer, crossPage.ViewGuard, remote.next.ID))
	localOptions, err := workItemServiceForTest(repo).LocalRelatedViewCreateOptions(ctx, workItemActorForTest(reviewer), left.ID, anchor.ID, viewID, localQuery.SourceID)
	must(t, err)
	crossOptions, err := crossSpace.ListCrossSpaceRelatedViewCreateOptions(ctx, store.CrossSpaceActorForTest(reviewer), left.ID, anchor.ID,
		store.CrossSpaceLinkQueryInput{ViewID: viewID, SourceID: crossQuery.SourceID})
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
	localCreate := func(value string) (store.Record, error) {
		return createRecordForTest(repo, ctx, reviewer, left.ID, store.CreateRecordInput{
			TypeID: localOptions.TypeID, Title: "关联视图内新建同项目交付",
			Values:                 map[string]json.RawMessage{localField: stringValue(value), localFlag: json.RawMessage(`false`)},
			ExpectedConfigRevision: &localOptions.ExpectedConfigRevision,
			InitialLinks:           []store.CreateRecordInitialLink{localOptions.InitialLink},
		}, createKey)
	}
	crossCreate := func(value string) (store.Record, error) {
		return createRecordForTest(repo, ctx, reviewer, right.ID, store.CreateRecordInput{
			TypeID: peer.TypeID, Title: "关联视图内新建跨空间交付",
			Values:                                  map[string]json.RawMessage{peerField: stringValue(value), peerFlag: json.RawMessage(`false`)},
			ExpectedConfigRevision:                  &peer.ConfigRevision,
			ExpectedCrossSpaceFieldBindingsRevision: &peer.CrossSpaceFieldBindingsRevision,
			CrossSpaceRelatedView: &store.CreateRecordCrossSpaceRelatedView{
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
	assertIDs(rows(read(reviewer, anchor.ID, store.RecordPageQuery{})),
		local.other.ID, remote.other.ID, local.next.ID, remote.next.ID, local.shared.ID, remote.shared.ID, createdLocal.ID, createdCross.ID)
	beforeRevoke := read(reviewer, anchor.ID, store.RecordPageQuery{Limit: 1})
	if beforeRevoke.NextCursor == "" {
		t.Fatal("missing cursor before permission-group revocation")
	}
	_, err = identityServiceForTest(repo).UpdateTenantPermissionGroup(ctx, identitySubjectForTest(admin), admin.RequestID, group.ID, store.UpdateTenantPermissionGroupInput{
		Name: group.Name, Revision: group.Revision, Active: true, MemberIDs: []string{},
	})
	must(t, err)
	_, err = workItemServiceForTest(repo).ReadRecordRelatedView(ctx, workItemActorForTest(reviewer), left.ID, anchor.ID, viewID, store.RecordPageQuery{Cursor: beforeRevoke.NextCursor})
	requireDomainError(t, err, http.StatusConflict, "stale_query_cursor")
	assertIDs(rows(read(reviewer, anchor.ID, store.RecordPageQuery{})), local.shared.ID, remote.shared.ID)
}
