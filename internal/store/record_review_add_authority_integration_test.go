package store_test

import (
	"errors"
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/reviewfixture"
)

func TestAddReviewElementRequiresCompleteAuthorityBeforeHiddenBindingOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	admin := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	assignee := store.Principal{TenantID: admin.TenantID, MemberID: "chen"}
	projectAdmin := store.Principal{TenantID: admin.TenantID, MemberID: "lin"}
	tenantAdmin := store.Principal{TenantID: admin.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, admin.TenantID, tenantAdmin.MemberID))

	project, err := createProjectInOwnSpace(repo, ctx, admin, store.CreateProjectInput{Name: "Manual review elements"})
	must(t, err)
	for _, member := range []struct {
		actor store.Principal
		role  string
	}{{assignee, "editor"}, {projectAdmin, "admin"}, {tenantAdmin, "editor"}} {
		_, err := definitionServiceForTest(repo).SetProjectMember(ctx, definitionActorForTest(admin), project.ID, member.actor.MemberID, member.role)
		must(t, err)
	}
	const key = "manual-supplement"
	definition := reviewElementConfiguration()
	for i := range definition.Roles {
		if definition.Roles[i].ID == "pm" {
			definition.Roles[i].Multiple = true
		}
	}
	definition.Types[1].Visibility = "participants"
	definition.Workflows[0].NodeFlow.Nodes[0].PlanDeliverables = nil
	definition.ReviewElements = []store.ProjectReviewElementDefinition{
		{Key: key, TargetTypeID: "element", Title: "Private supplemental evidence", Trimmable: true},
	}
	_, err = publishProjectDefinition(ctx, repo, admin, project.ID, definition)
	must(t, err)
	create := func() store.Record {
		t.Helper()
		record, err := createRecordForTest(repo, ctx, admin, project.ID, store.CreateRecordInput{
			TypeID: "requirement", Title: "Comparable review",
			RoleAssignments: map[string][]string{"pm": {assignee.MemberID, tenantAdmin.MemberID}},
		}, "")
		must(t, err)
		return record
	}
	occupied, empty := create(), create()
	add := func(actor store.Principal, recordID string, revision store.RecordNodeRevision) error {
		t.Helper()
		_, err := store.ReviewForTest(repo).AddRecordReviewElement(ctx, actor, project.ID, recordID, "review",
			reviewfixture.AddRecordReviewElementInput{Revision: revision, Attempt: 1, ElementKey: key})
		return err
	}
	adminRevision := func(recordID string) store.RecordNodeRevision {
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
	for _, actor := range []store.Principal{assignee, tenantAdmin} {
		_, err := readWorkItemRecord(repo, ctx, actor, project.ID, hiddenID)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	}

	for _, actor := range []store.Principal{assignee, projectAdmin, tenantAdmin} {
		var paired [2]string
		for index, recordID := range []string{occupied.ID, empty.ID} {
			node := reviewNodeFixture(t, repo, actor, project.ID, recordID, "review")
			if node.TrimReviewElementRevision != "" || node.AddReviewElementRevision != "" {
				t.Fatalf("actor %s received incorrect review capabilities: %+v", actor.MemberID, node)
			}
			err := add(actor, recordID, unmatchedReviewNodeRevision)
			requireDomainError(t, err, http.StatusForbidden, "review_element_add_authority_required")
			var problem *store.Error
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
