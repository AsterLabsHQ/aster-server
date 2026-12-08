package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestDirectNodeActionRequiresMemberSubjectOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := store.New(openProjectModelTestDB(t, ctx))
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	project, err := createProjectInOwnSpace(repo, ctx, owner, store.CreateProjectInput{Name: "Member node actions"})
	must(t, err)
	definition := reviewElementConfiguration()
	definition.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables = nil
	_, err = publishProjectDefinition(ctx, repo, owner, project.ID, definition)
	must(t, err)
	record, err := createRecordForTest(repo, ctx, owner, project.ID, store.CreateRecordInput{
		TypeID: "requirement", Title: "Reviewable item", RoleAssignments: map[string][]string{"pm": {owner.MemberID}},
	}, "")
	must(t, err)
	before, err := repo.RecordNodeFlow(ctx, owner, project.ID, record.ID)
	must(t, err)
	attempt := requireNodeState(t, before, "review", "active").Attempt

	scopes := []string{store.ApplicationScopeWorkItemsRead, store.ApplicationScopeWorkItemsWrite}
	credential := installLinkTestApplication(t, repo, owner, project, "Node action installation", "editor", scopes)
	installation := issueEventTestPrincipal(t, repo, credential, scopes)
	if readable, err := readWorkItemRecord(repo, ctx, installation, project.ID, record.ID); err != nil || readable.ID != record.ID {
		t.Fatalf("installation fixture lacks access to the underlying item: %+v, %v", readable, err)
	}
	mixed := installation
	mixed.MemberID = owner.MemberID
	action := store.RecordNodeActionInput{Revision: requireNodeState(t, before, "review", "active").ActionRevision, Attempt: attempt, Action: "confirm"}

	for _, node := range []string{"review", "missing-node"} {
		_, err = repo.ActOnRecordNode(ctx, installation, project.ID, record.ID, node, action)
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
		_, err = repo.ActOnRecordNode(ctx, mixed, project.ID, record.ID, node, action)
		requireDomainError(t, err, http.StatusUnauthorized, "invalid_token")
	}
	wrongRound := action
	wrongRound.Attempt++
	_, err = repo.ActOnRecordNode(ctx, installation, project.ID, record.ID, "review", wrongRound)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = repo.ActOnRecordNode(ctx, owner, project.ID, record.ID, "review", wrongRound)
	requireDomainError(t, err, http.StatusConflict, "node_attempt_conflict")

	after, err := repo.ActOnRecordNode(ctx, owner, project.ID, record.ID, "review", action)
	must(t, err)
	requireNodeState(t, after, "review", "completed")
	if after.Revision <= before.Revision {
		t.Fatalf("the authorized member action did not advance the record: %+v", after)
	}
}
