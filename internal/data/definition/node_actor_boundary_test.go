package definition_test

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestDirectNodeActionRequiresMemberSubjectOnPostgres(t *testing.T) {
	ctx := t.Context()
	repo := projectfixture.New(pgfixture.Open(t, ctx))
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	project, err := createDefinitionProject(ctx, repo, owner, configmodel.CreateProjectInput{Name: "Member node actions"})
	must(t, err)
	definition := projectfixture.ReviewElementDefinition()
	definition.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables = nil
	_, err = publishProjectDefinition(ctx, repo, owner, project.ID, definition)
	must(t, err)
	record, err := repo.WorkItems.CreateWorkItem(ctx, workItemActor(owner), project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "requirement", Title: "Reviewable item", RoleAssignments: map[string][]string{"pm": {owner.MemberID}},
	}, "")
	must(t, err)
	before, err := repo.Nodes.RecordNodeFlow(ctx, workItemActor(owner), project.ID, record.ID)
	must(t, err)
	attempt := requireNodeState(t, before, "review", "active").Attempt

	scopes := []string{"work_items:read", "work_items:write"}
	credential := installLinkTestApplication(t, repo, owner, project, "Node action installation", "editor", scopes)
	installation := issueEventTestPrincipal(t, repo, credential, scopes)
	if readable, err := repo.WorkItems.Record(ctx, workItemActor(installation), project.ID, record.ID); err != nil || readable.ID != record.ID {
		t.Fatalf("installation fixture lacks access to the underlying item: %+v, %v", readable, err)
	}
	delegated, err := authz.NewDelegatedSubject(testSubject(installation), testSubject(owner))
	must(t, err)
	mixed := workitemmodel.Actor{Subject: delegated, Bearer: testBearer(installation)}
	action := workitemmodel.RecordNodeActionInput{Revision: requireNodeState(t, before, "review", "active").ActionRevision, Attempt: attempt, Action: "confirm"}

	for _, node := range []string{"review", "missing-node"} {
		_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActor(installation), project.ID, record.ID, node, action)
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
		_, err = repo.Nodes.ActOnRecordNode(ctx, mixed, project.ID, record.ID, node, action)
		requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	}
	wrongRound := action
	wrongRound.Attempt++
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActor(installation), project.ID, record.ID, "review", wrongRound)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = repo.Nodes.ActOnRecordNode(ctx, workItemActor(owner), project.ID, record.ID, "review", wrongRound)
	requireDomainError(t, err, http.StatusConflict, "node_attempt_conflict")

	after, err := repo.Nodes.ActOnRecordNode(ctx, workItemActor(owner), project.ID, record.ID, "review", action)
	must(t, err)
	requireNodeState(t, after, "review", "completed")
	if after.Revision <= before.Revision {
		t.Fatalf("the authorized member action did not advance the record: %+v", after)
	}
}
