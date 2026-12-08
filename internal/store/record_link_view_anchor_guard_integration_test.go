package store_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/workitemfixture"
)

func readRelatedViewAnchorRevision(t *testing.T, repo *store.Store, actor store.Principal, projectID, id string) store.WorkItemRevision {
	t.Helper()
	record, err := readWorkItemRecord(repo, t.Context(), actor, projectID, id)
	must(t, err)
	if !record.WorkItemRevision.Valid() {
		t.Fatal("work item did not return a scoped revision")
	}
	return record.WorkItemRevision
}

func TestRecordLinkViewAnchorGuardOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	editor := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(admin), "按详情表单关联工作项")
	must(t, err)
	const viewID, sourceID, relationID = "dependencies", "primary", "followup"
	const defaultForm, reviewForm = "request-detail", "review-detail"
	form := func(id string, filter *store.RecordQueryFilter) store.ProjectForm {
		return store.ProjectForm{ID: id, Key: id, Name: id, Context: "detail", TypeID: "request",
			DetailLayout: &store.ProjectDetailLayout{Tabs: []store.ProjectDetailLayoutTab{{ID: "links", Name: "关联",
				RelatedViews: []store.ProjectDetailRelatedView{{ID: viewID, Name: "待跟踪",
					Sources: []store.ProjectDetailRelatedViewSource{{ID: sourceID, Name: "缺陷", RelationID: relationID, Direction: "outbound", Filter: filter}},
					Columns: []store.ProjectRelatedViewColumn{{Kind: "title"}},
				}},
			}}},
		}
	}
	config := store.ProjectDefinition{
		Revision: 1,
		Types: []store.ProjectWorkItemType{
			{ID: "request", Key: "request", Name: "需求", DetailFormID: defaultForm, RoleIDs: []string{"qa"},
				DetailFormVariants: []store.ProjectDetailFormVariant{{FormID: reviewForm, RoleIDs: []string{"qa"}}}},
			{ID: "issue", Key: "issue", Name: "缺陷", FieldBindings: []store.ProjectFieldBinding{{FieldID: "severity"}}},
		},
		Roles:     []store.ProjectRoleDefinition{{ID: "qa", Key: "qa", Name: "评审"}},
		Fields:    []store.ProjectField{{ID: "severity", Key: "severity", Name: "严重度", Kind: "text"}},
		Relations: []store.Relation{{ID: relationID, Name: "缺陷跟踪", ReverseName: "涉及需求", SourceTypeID: "request", TargetTypeID: "issue"}},
		Forms: []store.ProjectForm{
			form(defaultForm, &store.RecordQueryFilter{FieldID: "severity", Operator: "is_set"}),
			form(reviewForm, &store.RecordQueryFilter{FieldID: "severity", Operator: "eq", Value: json.RawMessage(`"critical"`)}),
		},
	}
	release := publishDefinitionFixture(t, repo, admin, space.ID, config)
	project, err := createProjectFromDefinition(ctx, repo, admin, store.CreateProjectInput{Name: "详情表单防过期", SpaceID: space.ID}, release.Revision)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, editor.MemberID, "editor")
	must(t, err)
	anchor, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{TypeID: "request", Title: "需求"}, "")
	must(t, err)
	severity := map[string]json.RawMessage{"severity": json.RawMessage(`"critical"`)}
	for _, title := range []string{"缺陷甲", "缺陷乙"} {
		_, err := createRecordForTest(repo, ctx, editor, project.ID, store.CreateRecordInput{TypeID: "issue", Title: title, Values: severity}, "")
		must(t, err)
	}
	query := workitemfixture.RecordLinkCandidateQuery{ViewID: viewID, SourceID: sourceID, Limit: 1}
	load := func() workitemfixture.RecordLinkCandidatePage {
		t.Helper()
		result, err := workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(editor), project.ID, anchor.ID, query)
		must(t, err)
		if len(result.Items) != 1 || result.NextCursor == "" {
			t.Fatalf("expected one candidate and a cursor: %+v", result)
		}
		return result
	}
	first := load()
	if first.FormID != defaultForm || !first.AnchorRevision.Valid() {
		t.Fatalf("candidate page lacked the anchor form and revision: %+v", first)
	}
	command := func(page workitemfixture.RecordLinkCandidatePage) workitemfixture.CreateRecordLinkFromViewInput {
		return workitemfixture.CreateRecordLinkFromViewInput{ViewID: viewID, SourceID: sourceID, RecordID: page.Items[0].ID,
			ExpectedConfigRevision: page.ConfigRevision, ExpectedFormID: page.FormID, ExpectedAnchorRevision: page.AnchorRevision}
	}
	staleAttach := func(input workitemfixture.CreateRecordLinkFromViewInput) {
		t.Helper()
		_, err := workItemServiceForTest(repo).CreateRecordLinkFromView(ctx, workItemActorForTest(editor), project.ID, anchor.ID, input)
		requireDomainError(t, err, http.StatusConflict, "stale_record_link_view")
	}
	staleCursor := func(cursor string) {
		t.Helper()
		next := query
		next.Cursor = cursor
		_, err := workItemServiceForTest(repo).ListRecordLinkCandidates(ctx, workItemActorForTest(editor), project.ID, anchor.ID, next)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	}
	title := "改名后的需求"
	anchor, err = updateRecordForTest(repo, ctx, admin, project.ID, anchor.ID, store.UpdateRecordInput{Revision: anchor.Revision, Title: &title})
	must(t, err)
	staleAttach(command(first))
	staleCursor(first.NextCursor)
	renamed := load()
	if renamed.FormID != first.FormID || renamed.AnchorRevision == first.AnchorRevision || renamed.ConfigRevision != first.ConfigRevision {
		t.Fatalf("isolated anchor revision scenario changed its form or config: %+v", renamed)
	}
	anchor, err = updateRecordForTest(repo, ctx, admin, project.ID, anchor.ID, store.UpdateRecordInput{
		Revision: anchor.Revision, RoleAssignments: map[string][]string{"qa": {editor.MemberID}},
	})
	must(t, err)
	current := load()
	if current.FormID != reviewForm || current.ConfigRevision != renamed.ConfigRevision || current.AnchorRevision == renamed.AnchorRevision {
		t.Fatalf("role switch did not select the new form under the same configuration: %+v", current)
	}
	staleCursor(renamed.NextCursor)
	wrongForm := command(current)
	wrongForm.ExpectedFormID = defaultForm
	staleAttach(wrongForm)

	createInput := store.CreateRecordInput{TypeID: "issue", Title: "从详情表单创建", Values: severity, ExpectedConfigRevision: &current.ConfigRevision,
		InitialLinks: []store.CreateRecordInitialLink{{RelationID: relationID, Direction: "reverse", RecordID: anchor.ID,
			ViewID: viewID, SourceID: sourceID, ExpectedFormID: defaultForm, ExpectedAnchorRevision: current.AnchorRevision}},
	}
	_, err = createRecordForTest(repo, ctx, editor, project.ID, createInput, "stale-form")
	requireDomainError(t, err, http.StatusConflict, "stale_record_link_view")
	createInput.InitialLinks[0].ExpectedFormID = reviewForm
	createInput.InitialLinks[0].ExpectedAnchorRevision = renamed.AnchorRevision
	_, err = createRecordForTest(repo, ctx, editor, project.ID, createInput, "stale-anchor")
	requireDomainError(t, err, http.StatusConflict, "stale_record_link_view")
	var created, links, events int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM records WHERE (tenant_id, project_id, title) = ($1, $2, $3)),
		(SELECT count(*) FROM record_links WHERE (tenant_id, project_id, relation_id) = ($1, $2, $4)),
		(SELECT count(*) FROM event_outbox WHERE (tenant_id, project_id) = ($1, $2) AND event_type = 'work_item.linked')`,
		admin.TenantID, project.ID, createInput.Title, relationID).Scan(&created, &links, &events))
	if created != 0 || links != 0 || events != 0 {
		t.Fatalf("stale commands wrote new records, links or events: %d, %d, %d", created, links, events)
	}

	_, err = workItemServiceForTest(repo).CreateRecordLinkFromView(ctx, workItemActorForTest(editor), project.ID, anchor.ID, command(current))
	must(t, err)
	createInput.InitialLinks[0].ExpectedAnchorRevision = current.AnchorRevision
	_, err = createRecordForTest(repo, ctx, editor, project.ID, createInput, "current-view")
	must(t, err)
}
