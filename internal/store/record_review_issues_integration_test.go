package store_test

import (
	"net/http"
	"slices"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/reviewfixture"
)

const unmatchedReviewNodeRevision store.RecordNodeRevision = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"

func reviewNodeFixture(t *testing.T, repo *store.Store, actor store.Principal, projectID, recordID, nodeID string) store.RecordNode {
	t.Helper()
	flow, err := repo.RecordNodeFlow(t.Context(), actor, projectID, recordID)
	must(t, err)
	for _, node := range flow.Nodes {
		if node.NodeID == nodeID {
			return node
		}
	}
	t.Fatalf("node %s missing on %s", nodeID, recordID)
	return store.RecordNode{}
}

func TestRecordReviewIssueTransactionAndVisiblePaginationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	viewer := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	other := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "评审问题事务"})
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, viewer.MemberID, "viewer")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, other.MemberID, "editor")
	must(t, err)

	definition := reviewElementConfiguration()
	definition.Types = append(definition.Types, store.ProjectWorkItemType{
		ID: "issue", Key: "issue", Name: "问题", Visibility: "participants",
	})
	definition.Relations = append(definition.Relations, store.Relation{
		ID: "issue-review", Name: "来源评审", ReverseName: "提出的问题", SourceTypeID: "issue", TargetTypeID: "requirement",
	})
	node := &definition.Workflows[0].NodeFlow.Nodes[0]
	node.Issues = &store.ProjectNodeReviewIssues{TypeID: "issue", RelationID: "issue-review"}
	node.PlanDeliverables.Generate = []store.ProjectPlanDeliverableGeneration{{ID: "evidence", Title: "参考要素", TargetTypeID: "element"}}
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)
	parent, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "requirement", Title: "需求评审", RoleAssignments: map[string][]string{"pm": {admin.MemberID}},
	}, "")
	must(t, err)
	var elementID string
	must(t, db.QueryRowContext(ctx, `SELECT deliverable_id FROM record_plan_generated_deliverables
		WHERE (tenant_id,project_id,source_id,source_node_id)=($1,$2,$3,'review')`,
		admin.TenantID, project.ID, parent.ID).Scan(&elementID))

	reviews := store.ReviewForTest(repo)
	input := reviewfixture.RaiseRecordReviewIssueInput{
		Revision: reviewNodeFixture(t, repo, admin, project.ID, parent.ID, "review").RaiseReviewIssueRevision,
		Attempt:  1, Title: "接口缺少错误码", AssigneeIDs: []string{viewer.MemberID}, ElementRecordID: elementID,
	}
	_, err = reviews.RaiseRecordReviewIssue(ctx, other, project.ID, parent.ID, "review", input)
	requireDomainError(t, err, http.StatusForbidden, "review_issue_action_forbidden")
	if deniedNode := reviewNodeFixture(t, repo, other, project.ID, parent.ID, "review"); deniedNode.RaiseReviewIssueRevision != "" {
		t.Fatal("an editor outside node ownership received a raise-issue proof")
	}
	invalidElement := input
	invalidElement.Revision = unmatchedReviewNodeRevision
	invalidElement.ElementRecordID = parent.ID
	_, err = reviews.RaiseRecordReviewIssue(ctx, admin, project.ID, parent.ID, "review", invalidElement)
	requireDomainError(t, err, http.StatusBadRequest, "invalid_review_issue_element")

	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT reject_review_issue_event
		CHECK (event_type <> 'work_item.review_issue_raised') NOT VALID`)
	must(t, err)
	if _, err := reviews.RaiseRecordReviewIssue(ctx, admin, project.ID, parent.ID, "review", input); err == nil {
		t.Fatal("expected outbox failure to abort issue creation")
	}
	var records, receipts, links int
	must(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM records WHERE (tenant_id,project_id,type_id)=($1,$2,'issue')),
		(SELECT count(*) FROM record_review_issues WHERE (tenant_id,project_id,source_record_id)=($1,$2,$3)),
		(SELECT count(*) FROM record_links WHERE (tenant_id,project_id,relation_id,target_id)=($1,$2,'issue-review',$3))`,
		admin.TenantID, project.ID, parent.ID).Scan(&records, &receipts, &links))
	if records != 0 || receipts != 0 || links != 0 {
		t.Fatalf("failed issue creation committed records=%d, receipts=%d, links=%d", records, receipts, links)
	}
	current, err := readWorkItemRecord(repo, ctx, admin, project.ID, parent.ID)
	must(t, err)
	if current.Revision != parent.Revision || reviewNodeFixture(t, repo, admin, project.ID, parent.ID, "review").RaiseReviewIssueRevision != input.Revision {
		t.Fatalf("failed issue creation advanced source revision to %d", current.Revision)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT reject_review_issue_event`)
	must(t, err)

	first, err := reviews.RaiseRecordReviewIssue(ctx, admin, project.ID, parent.ID, "review", input)
	must(t, err)
	if !first.SourceNodeRevision.Valid() || first.SourceNodeRevision == input.Revision || first.Issue.RecordID == "" || first.Issue.ElementRecordID != elementID ||
		first.Issue.Attempt != 1 || first.Issue.Closed || !slices.Equal(first.Issue.AssigneeIDs, input.AssigneeIDs) {
		t.Fatalf("unexpected issue receipt: %+v", first)
	}
	var persisted bool
	must(t, db.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM record_links
		WHERE (tenant_id,project_id,relation_id,source_id,target_id)=($1,$2,'issue-review',$3,$4))`,
		admin.TenantID, project.ID, first.Issue.RecordID, parent.ID).Scan(&persisted))
	if !persisted {
		t.Fatal("the configured issue→review relation was not created")
	}
	_, err = reviews.RaiseRecordReviewIssue(ctx, admin, project.ID, parent.ID, "review", input)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	input.Revision, input.Title = first.SourceNodeRevision, "补充错误码文档"
	second, err := reviews.RaiseRecordReviewIssue(ctx, admin, project.ID, parent.ID, "review", input)
	must(t, err)
	input.Revision, input.Title, input.AssigneeIDs = second.SourceNodeRevision, "受限问题", []string{other.MemberID}
	_, err = reviews.RaiseRecordReviewIssue(ctx, admin, project.ID, parent.ID, "review", input)
	must(t, err)
	page, err := reviews.RecordReviewIssues(ctx, viewer, project.ID, parent.ID, "review", 1, store.RecordPageQuery{Limit: 1})
	must(t, err)
	if len(page.Items) != 1 || page.Items[0].RecordID != second.Issue.RecordID || page.NextCursor == "" {
		t.Fatalf("the inaccessible newest issue affected page one: %+v", page)
	}
	next, err := reviews.RecordReviewIssues(ctx, viewer, project.ID, parent.ID, "review", 1,
		store.RecordPageQuery{Limit: 1, Cursor: page.NextCursor})
	must(t, err)
	if len(next.Items) != 1 || next.Items[0].RecordID != first.Issue.RecordID || next.NextCursor != "" {
		t.Fatalf("incorrect visible second page: %+v", next)
	}
	_, err = reviews.RecordReviewIssues(ctx, viewer, project.ID, parent.ID, "review", 2,
		store.RecordPageQuery{Limit: 1, Cursor: page.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	flow, err := repo.ActOnRecordNode(ctx, admin, project.ID, parent.ID, "review", store.RecordNodeActionInput{
		Revision: reviewNodeFixture(t, repo, admin, project.ID, parent.ID, "review").ActionRevision, Attempt: 1, Action: "confirm",
	})
	must(t, err)
	if flow.State != "completed" {
		t.Fatalf("a node with blockCompletion=none was blocked by open issues: %+v", flow)
	}

	paired, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
		TypeID: "requirement", Title: "Other editor's review", RoleAssignments: map[string][]string{"pm": {other.MemberID}},
	}, "")
	must(t, err)
	otherNode := reviewNodeFixture(t, repo, other, project.ID, paired.ID, "review")
	if !otherNode.RaiseReviewIssueRevision.Valid() {
		t.Fatal("the eligible editor has no raise-issue proof")
	}
	private, err := reviews.RaiseRecordReviewIssue(ctx, admin, project.ID, paired.ID, "review", reviewfixture.RaiseRecordReviewIssueInput{
		Revision: reviewNodeFixture(t, repo, admin, project.ID, paired.ID, "review").RaiseReviewIssueRevision,
		Attempt:  1, Title: "Administrator-only issue",
	})
	must(t, err)
	_, err = readWorkItemRecord(repo, ctx, other, project.ID, private.Issue.RecordID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	currentOther := reviewNodeFixture(t, repo, other, project.ID, paired.ID, "review")
	if currentOther.RaiseReviewIssueRevision != otherNode.RaiseReviewIssueRevision {
		t.Fatal("a hidden sibling issue advanced the editor's operation proof")
	}
	raisedByEditor, err := reviews.RaiseRecordReviewIssue(ctx, other, project.ID, paired.ID, "review", reviewfixture.RaiseRecordReviewIssueInput{
		Revision: otherNode.RaiseReviewIssueRevision, Attempt: 1, Title: "Finding from the responsible editor",
	})
	must(t, err)
	if !raisedByEditor.SourceNodeRevision.Valid() || raisedByEditor.SourceNodeRevision == otherNode.RaiseReviewIssueRevision {
		t.Fatal("the editor did not receive a new proof after their own successful command")
	}
}
