package server_test

import (
	"errors"
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	reviewmodel "github.com/AsterLabsHQ/aster-server/internal/biz/review/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestAddReviewElementRequiresCompleteAuthorityBeforeHiddenBindingOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	repo := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	assignee := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	projectAdmin := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	tenantAdmin := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	must(t, repo.BootstrapTenantAdmin(ctx, admin.TenantID, tenantAdmin.MemberID))

	project, err := createAPITestProjectInOwnSpace(t, repo, admin, configmodel.CreateProjectInput{Name: "Manual review elements"})
	must(t, err)
	for _, member := range []struct {
		actor testworld.Actor
		role  string
	}{{assignee, "editor"}, {projectAdmin, "admin"}, {tenantAdmin, "editor"}} {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.actor.MemberID, member.role)
		must(t, err)
	}
	const key = "manual-supplement"
	definition := projectfixture.ReviewElementDefinition()
	for i := range definition.Roles {
		if definition.Roles[i].ID == "pm" {
			definition.Roles[i].Multiple = true
		}
	}
	definition.Types[1].Visibility = "participants"
	definition.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables = nil
	definition.ReviewElements = []configmodel.ProjectReviewElementDefinition{
		{Key: key, TargetTypeID: "element", Title: "Private supplemental evidence", Trimmable: true},
	}
	_, err = publishAPITestDefinition(ctx, repo.Definition, definitionActorForAPITest(t, admin), project.ID, definition)
	must(t, err)
	create := func() workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, repo.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: "requirement", Title: "Comparable review",
			RoleAssignments: map[string][]string{"pm": {assignee.MemberID, tenantAdmin.MemberID}},
		}, "")
		must(t, err)
		return record
	}
	occupied, empty := create(), create()
	add := func(actor testworld.Actor, recordID string, revision workitemmodel.RecordNodeRevision) error {
		t.Helper()
		_, err := repo.Reviews.AddRecordReviewElement(ctx, reviewTestActor(t, actor), project.ID, recordID, "review",
			reviewmodel.AddRecordReviewElementInput{Revision: revision, Attempt: 1, ElementKey: key})
		return err
	}
	adminRevision := func(recordID string) workitemmodel.RecordNodeRevision {
		t.Helper()
		node := reviewNodeFixture(t, repo, admin, project.ID, recordID, "review")
		if !node.AddReviewElementRevision.Valid() {
			t.Fatalf("complete administrator did not receive an add proof for %s", recordID)
		}
		return node.AddReviewElementRevision
	}
	must(t, add(admin, occupied.ID, adminRevision(occupied.ID)))
	var hiddenID string
	must(t, db.QueryRowContext(ctx, `SELECT deliverable_id FROM record_plan_generated_deliverables
		WHERE (tenant_id,project_id,source_id,source_node_id,element_key)=($1,$2,$3,'review',$4)`,
		admin.TenantID, project.ID, occupied.ID, key).Scan(&hiddenID))
	for _, actor := range []testworld.Actor{assignee, tenantAdmin} {
		_, err := repo.WorkItems.Record(ctx, workItemActorForAPITest(t, actor), project.ID, hiddenID)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	}

	for _, actor := range []testworld.Actor{assignee, projectAdmin, tenantAdmin} {
		var paired [2]string
		for index, recordID := range []string{occupied.ID, empty.ID} {
			node := reviewNodeFixture(t, repo, actor, project.ID, recordID, "review")
			if node.TrimReviewElementRevision != "" || node.AddReviewElementRevision != "" {
				t.Fatalf("actor %s received incorrect review capabilities: %+v", actor.MemberID, node)
			}
			err := add(actor, recordID, unmatchedReviewNodeRevision)
			requireDomainError(t, err, http.StatusForbidden, "review_element_add_authority_required")
			var problem *errs.Error
			if !errors.As(err, &problem) {
				t.Fatalf("expected a stable review denial: %v", err)
			}
			paired[index] = problem.Message
		}
		if paired[0] != paired[1] {
			t.Fatalf("hidden binding changed the denial for %s: %+v", actor.MemberID, paired)
		}
	}
	requireDomainError(t, add(admin, occupied.ID, adminRevision(occupied.ID)), http.StatusConflict, "review_element_already_generated")
	must(t, add(admin, empty.ID, adminRevision(empty.ID)))
}
