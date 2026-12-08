package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func TestLocalRelatedViewSavedFilterWritesOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	const formID, viewID, sourceID, relationID = "detail", "followups", "primary", "followup"
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "已保存筛选的关联视图")
	must(t, err)
	view := store.ProjectDetailRelatedView{ID: viewID, Name: "跟踪",
		Columns:       []store.ProjectRelatedViewColumn{{Kind: "title"}},
		Collaborators: &store.ProjectRelatedViewCollaborators{AnyMember: true},
		Sources: []store.ProjectDetailRelatedViewSource{{ID: sourceID, Name: "本地结果", RelationID: relationID, Direction: "outbound",
			Filter: &store.RecordQueryFilter{FieldID: "review", Operator: "eq", Value: json.RawMessage(`"include"`)}}},
	}
	const mergedViewID, preferredRelation = "merged-followups", "preferred-followup"
	merged := store.ProjectDetailRelatedView{ID: mergedViewID, Name: "汇总跟踪", Collaborators: &store.ProjectRelatedViewCollaborators{},
		Sources: []store.ProjectDetailRelatedViewSource{
			{ID: "preferred", Name: "优先来源", RelationID: preferredRelation, Direction: "outbound"},
			view.Sources[0],
		},
		Columns: []store.ProjectRelatedViewColumn{{Kind: "title"}, {Kind: "field", ID: "decision", Name: "评审", FieldKind: "text",
			Mappings: []store.ProjectRelatedViewColumnMapping{
				{SourceID: "preferred", FieldID: "protected-review"}, {SourceID: sourceID, FieldID: "review"},
			}}},
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, store.ProjectDefinition{Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: formID},
			{ID: "issue", Key: "issue", Name: "缺陷", RoleIDs: []string{"reviewer"},
				FieldBindings: []store.ProjectFieldBinding{{FieldID: "review"}, {FieldID: "protected-review", ReadRoleIDs: []string{"reviewer"}}}},
		},
		Roles: []store.ProjectRoleDefinition{{ID: "reviewer", Key: "reviewer", Name: "评审人"}},
		Fields: []store.ProjectField{
			{ID: "review", Key: "review", Name: "评审", Kind: "text"},
			{ID: "protected-review", Key: "protected-review", Name: "内部评审", Kind: "text"},
		},
		Relations: []store.Relation{
			{ID: relationID, Name: "跟踪", ReverseName: "需求", SourceTypeID: "request", TargetTypeID: "issue"},
			{ID: preferredRelation, Name: "优先跟踪", ReverseName: "需求", SourceTypeID: "request", TargetTypeID: "issue"},
		},
		Forms: []store.ProjectForm{{ID: formID, Key: formID, TypeID: "request", Name: "详情", Context: "detail",
			DetailLayout: &store.ProjectDetailLayout{Tabs: []store.ProjectDetailLayoutTab{{ID: "items", Name: "关联", RelatedViews: []store.ProjectDetailRelatedView{view, merged}}}}}},
	})
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "跟踪项目", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	anchor, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "request", Title: "发布跟踪"}, "")
	must(t, err)
	issue := func(title, review string) store.Record {
		t.Helper()
		row, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "issue", Title: title,
			Values: map[string]json.RawMessage{"review": json.RawMessage(`"` + review + `"`)},
		}, "")
		must(t, err)
		return row
	}
	good := issue("include-title existing", "include")
	blocked := issue("excluded despite fitting the source", "include")
	adjustable := issue("source adjustment alone cannot match", "exclude")
	config, err := definitionServiceForTest(repo).Config(ctx, definitionActorForTest(admin), project.ID)
	must(t, err)
	guard := workitemfixture.RecordLinkViewAttachGuard{ViewID: viewID, SourceID: sourceID, ExpectedConfigRevision: config.Revision,
		ExpectedFormID: formID, ExpectedAnchorRevision: readRelatedViewAnchorRevision(t, repo, editor, project.ID, anchor.ID)}
	preview, err := workItemServiceForTest(repo).PreviewLocalRelatedViewAttach(ctx, workItemActorForTest(editor), project.ID, anchor.ID, guard, []string{adjustable.ID})
	must(t, err)
	if len(preview.Items) != 1 || len(preview.Items[0].Changes) != 1 {
		t.Fatalf("source adjustment was not planned: %+v", preview)
	}
	_, err = viewsServiceForTest(repo).PutRecordRelatedViewSettings(ctx, viewsActorForTest(editor), project.ID, anchor.ID, viewID, store.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: config.Revision, ExpectedFormID: formID, Operations: &workitemfixture.RecordRelatedViewOperations{
			Filter: &store.RecordQueryFilter{FieldID: "title", Operator: "contains", Value: json.RawMessage(`"include-title"`)},
		},
	})
	must(t, err)
	const createKey = "saved-filter-create-rollback"
	counts := func() [4]int {
		t.Helper()
		var result [4]int
		must(t, db.QueryRowContext(ctx, `SELECT
			(SELECT count(*) FROM records WHERE (tenant_id,project_id) = ($1,$2)),
			(SELECT count(*) FROM record_links WHERE (tenant_id,project_id) = ($1,$2)),
			(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id) = ($1,$2)),
			(SELECT count(*) FROM idempotency_keys WHERE (tenant_id,project_id,key) = ($1,$2,$3))`,
			editor.TenantID, project.ID, createKey).Scan(&result[0], &result[1], &result[2], &result[3]))
		return result
	}
	before := counts()
	writeMismatch := func(err error) {
		t.Helper()
		requireDomainError(t, err, http.StatusConflict, "related_view_saved_filter_mismatch")
		if got := counts(); got != before {
			t.Fatalf("mismatch committed a record, link, event or receipt: before %v, after %v", before, got)
		}
	}
	_, err = workItemServiceForTest(repo).BatchCreateRecordLinksFromView(ctx, workItemActorForTest(editor), project.ID, anchor.ID, guard, []string{good.ID, blocked.ID})
	writeMismatch(err)
	_, err = workItemServiceForTest(repo).CreateRecordLinkFromView(ctx, workItemActorForTest(editor), project.ID, anchor.ID, workitemfixture.CreateRecordLinkFromViewInput{
		ViewID: viewID, SourceID: sourceID, RecordID: blocked.ID, ExpectedConfigRevision: config.Revision,
		ExpectedFormID: formID, ExpectedAnchorRevision: guard.ExpectedAnchorRevision,
	})
	writeMismatch(err)
	_, err = workItemServiceForTest(repo).PreviewLocalRelatedViewAttach(ctx, workItemActorForTest(editor), project.ID, anchor.ID, guard, []string{adjustable.ID})
	writeMismatch(err)
	_, err = workItemServiceForTest(repo).ConfirmLocalRelatedViewAttach(ctx, workItemActorForTest(editor), project.ID, anchor.ID, guard, []string{adjustable.ID}, preview.PreviewHash)
	writeMismatch(err)
	updated, err := readWorkItemRecord(repo, ctx, editor, project.ID, adjustable.ID)
	must(t, err)
	if updated.Revision != adjustable.Revision || string(updated.Values["review"]) != `"exclude"` {
		t.Fatalf("rejected confirmation changed existing fields: %+v", updated)
	}
	newIssue := store.CreateRecordInput{TypeID: "issue", Title: "excluded guarded create", ExpectedConfigRevision: &config.Revision,
		Values: map[string]json.RawMessage{"review": json.RawMessage(`"include"`)}, InitialLinks: []store.CreateRecordInitialLink{
			{RelationID: relationID, Direction: "reverse", RecordID: anchor.ID, ViewID: viewID, SourceID: sourceID,
				ExpectedFormID: formID, ExpectedAnchorRevision: guard.ExpectedAnchorRevision},
		},
	}
	_, err = createRecordForTest(repo, ctx, editor, project.ID, newIssue, createKey)
	writeMismatch(err)
	_, err = workItemServiceForTest(repo).BatchCreateRecordLinksFromView(ctx, workItemActorForTest(editor), project.ID, anchor.ID, guard, []string{good.ID})
	must(t, err)
	newIssue.Title = "include-title guarded create"
	created, err := createRecordForTest(repo, ctx, editor, project.ID, newIssue, createKey)
	must(t, err)

	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(editor), project.ID, store.CreateLinkInput{RelationID: relationID, SourceID: anchor.ID, TargetID: blocked.ID})
	must(t, err)
	newIssue.Title = "excluded direct create"
	newIssue.InitialLinks = []store.CreateRecordInitialLink{{RelationID: relationID, Direction: "reverse", RecordID: anchor.ID}}
	_, err = createRecordForTest(repo, ctx, editor, project.ID, newIssue, "")
	must(t, err)
	page, err := workItemServiceForTest(repo).ReadRecordRelatedView(ctx, workItemActorForTest(editor), project.ID, anchor.ID, viewID, store.RecordPageQuery{})
	must(t, err)
	if len(page.Items) != 2 || !slices.Equal([]string{page.Items[0].RecordID, page.Items[1].RecordID}, []string{created.ID, good.ID}) {
		t.Fatalf("saved membership was not enforced by displayed rows: %+v", page)
	}

	conflicting, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "issue", Title: "不同来源给出不同判定",
		Values: map[string]json.RawMessage{"review": json.RawMessage(`"include"`), "protected-review": json.RawMessage(`"exclude"`)},
	}, "")
	must(t, err)
	_, err = workItemServiceForTest(repo).CreateLink(ctx, workItemActorForTest(admin), project.ID, store.CreateLinkInput{RelationID: preferredRelation, SourceID: anchor.ID, TargetID: conflicting.ID})
	must(t, err)
	_, err = viewsServiceForTest(repo).PutRecordRelatedViewSettings(ctx, viewsActorForTest(admin), project.ID, anchor.ID, mergedViewID, store.RecordRelatedViewSettingsInput{
		ExpectedConfigRevision: config.Revision, ExpectedFormID: formID, Operations: &workitemfixture.RecordRelatedViewOperations{
			Filter: &store.RecordQueryFilter{FieldID: "decision", Operator: "eq", Value: json.RawMessage(`"include"`)},
		},
	})
	must(t, err)
	mergedGuard := guard
	mergedGuard.ViewID = mergedViewID
	before = counts()
	_, err = workItemServiceForTest(repo).BatchCreateRecordLinksFromView(ctx, workItemActorForTest(admin), project.ID, anchor.ID, mergedGuard, []string{conflicting.ID})
	requireDomainError(t, err, http.StatusConflict, "stale_record_link_view")
	adminAnchor, err := readWorkItemRecord(repo, ctx, admin, project.ID, anchor.ID)
	must(t, err)
	adminGuard := mergedGuard
	adminGuard.ExpectedAnchorRevision = adminAnchor.WorkItemRevision
	_, err = workItemServiceForTest(repo).BatchCreateRecordLinksFromView(ctx, workItemActorForTest(admin), project.ID, anchor.ID, adminGuard, []string{conflicting.ID})
	writeMismatch(err)
	_, err = workItemServiceForTest(repo).BatchCreateRecordLinksFromView(ctx, workItemActorForTest(editor), project.ID, anchor.ID, mergedGuard, []string{conflicting.ID})
	must(t, err)
	adminPage, err := workItemServiceForTest(repo).ReadRecordRelatedView(ctx, workItemActorForTest(admin), project.ID, anchor.ID, mergedViewID, store.RecordPageQuery{})
	must(t, err)
	viewerPage, err := workItemServiceForTest(repo).ReadRecordRelatedView(ctx, workItemActorForTest(editor), project.ID, anchor.ID, mergedViewID, store.RecordPageQuery{})
	must(t, err)
	includes := func(page workitemfixture.RecordRelatedViewPage) bool {
		return slices.ContainsFunc(page.Items, func(row workitemfixture.RecordRelatedViewItem) bool { return row.RecordID == conflicting.ID })
	}
	if includes(adminPage) || !includes(viewerPage) {
		t.Fatalf("guarded attachment and merged view disagree on the first readable column: admin %+v, editor %+v", adminPage, viewerPage)
	}
}
