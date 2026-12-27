package definition_test

import (
	"net/http"
	"reflect"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestPinnedReviewIssuesDoNotChangePublicNodePageOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	viewer := testworld.Actor{TenantID: owner.TenantID, MemberID: "chen"}
	project, err := createDefinitionProject(ctx, repo, owner, configmodel.CreateProjectInput{Name: "Pinned review issue visibility"})
	must(t, err)
	_, err = repo.Definition.SetProjectMember(ctx, definitionActorForTest(owner), project.ID, viewer.MemberID, "viewer")
	must(t, err)

	definition := projectfixture.ReviewElementDefinition()
	definition.Types = append(definition.Types, configmodel.ProjectWorkItemType{
		ID: "issue", Key: "issue", Name: "Issue", Visibility: "participants",
	})
	definition.Relations = append(definition.Relations, configmodel.Relation{
		ID: "issue-review", Name: "Review origin", ReverseName: "Review issues", SourceTypeID: "issue", TargetTypeID: "requirement",
	})
	review := &definition.Workflows[0].NodeFlow.Nodes[0]
	review.Restricted = true
	review.PlanDeliverables = nil
	review.Issues = &configmodel.ProjectNodeReviewIssues{TypeID: "issue", RelationID: "issue-review"}
	_, err = publishProjectDefinition(ctx, repo, owner, project.ID, definition)
	must(t, err)

	create := func() workitemmodel.Record {
		t.Helper()
		record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "requirement", Title: "Review item", RoleAssignments: map[string][]string{"pm": {owner.MemberID}},
		}, "")
		must(t, err)
		return record
	}
	withoutIssue, withIssue := create(), create()
	oldFlow, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(owner), project.ID, withIssue.ID)
	must(t, err)
	oldRound := requireNodeState(t, oldFlow, "review", "active").Attempt
	reviews := repo.Reviews
	issue, err := reviews.RaiseRecordReviewIssue(ctx, reviewActor(owner), project.ID, withIssue.ID, "review", reviewmodel.RaiseRecordReviewIssueInput{
		Revision: requireNodeState(t, oldFlow, "review", "active").RaiseReviewIssueRevision, Attempt: oldRound, Title: "Issue in the restricted round",
		AssigneeIDs: []string{viewer.MemberID},
	})
	must(t, err)
	if readable, err := repo.WorkItems.Record(ctx, workItemActor(viewer), project.ID, issue.Issue.RecordID); err != nil || readable.ID != issue.Issue.RecordID {
		t.Fatalf("fixture must grant the viewer access to the issue work item, separately from its review pin: %+v, %v", readable, err)
	}

	query := func(actor testworld.Actor, recordID string, round int) (reviewmodel.RecordReviewIssuePage, error) {
		return reviews.RecordReviewIssues(ctx, reviewActor(actor), project.ID, recordID, "review", round, reviewmodel.RecordReviewIssueQuery{Limit: 1})
	}
	for _, item := range []workitemmodel.Record{withoutIssue, withIssue} {
		_, err = query(viewer, item.ID, oldRound)
		requireDomainError(t, err, http.StatusNotFound, "node_not_found")
	}
	release, err := editProjectDefinition(ctx, repo, owner, project.ID, func(draft *configmodel.ProjectDefinition) {
		draft.Workflows[0].NodeFlow.Nodes[0].Restricted = false
	})
	must(t, err)
	currentRounds := make([]int, 0, 2)
	for _, item := range []workitemmodel.Record{withoutIssue, withIssue} {
		input := workitemmodel.RecordWorkflowMigrationInput{ExpectedConfigRevision: release.Revision,
			Records: []workitemmodel.RecordWorkflowMigrationRecordInput{{
				RecordID: item.ID, ExpectedRevision: currentWorkItemRevision(t, repo, owner, project.ID, item.ID), TargetWorkflowID: "requirement-review",
			}},
		}
		preview, err := repo.WorkItems.PreviewRecordWorkflowMigration(ctx, workItemActor(owner), project.ID, input)
		must(t, err)
		_, err = repo.WorkItems.ApplyRecordWorkflowMigration(ctx, workItemActor(owner), project.ID, input, preview.PreviewHash)
		must(t, err)
		current, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(owner), project.ID, item.ID)
		must(t, err)
		active := requireNodeState(t, current, "review", "active")
		if active.Attempt <= oldRound {
			t.Fatalf("migration did not open a distinct current attempt: %+v", active)
		}
		currentRounds = append(currentRounds, active.Attempt)
	}

	ownerPage, err := query(owner, withIssue.ID, oldRound)
	must(t, err)
	if len(ownerPage.Items) != 1 || ownerPage.Items[0].RecordID != issue.Issue.RecordID || ownerPage.NextCursor != "" {
		t.Fatalf("authorized owner lost the original issue: %+v", ownerPage)
	}
	scopes := []string{"work_items:read"}
	credential := installLinkTestApplication(t, repo, owner, project, "Review issue reader", "viewer", scopes)
	installation := issueEventTestPrincipal(t, repo, credential, scopes)

	for _, actor := range []testworld.Actor{viewer, installation} {
		visible, err := query(actor, withIssue.ID, currentRounds[1])
		must(t, err)
		if len(visible.Items) != 0 || visible.NextCursor != "" {
			t.Fatalf("current public round unexpectedly contains an old issue: %+v", visible)
		}
		left, err := query(actor, withoutIssue.ID, oldRound)
		must(t, err)
		right, err := query(actor, withIssue.ID, oldRound)
		must(t, err)
		if !reflect.DeepEqual(left, right) || len(right.Items) != 0 || right.NextCursor != "" {
			t.Fatalf("private issue changed the visible response: without=%+v with=%+v", left, right)
		}
	}
}

func reviewActor(actor testworld.Actor) reviewmodel.Actor {
	return reviewmodel.Actor{Subject: testSubject(actor), Bearer: testBearer(actor), RequestID: actor.RequestID}
}
