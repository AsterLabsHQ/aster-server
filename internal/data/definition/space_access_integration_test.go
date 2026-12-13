package definition_test

import (
	"net/http"
	"testing"
	"time"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
)

func TestDefinitionApprovalRollsBackMembershipAndNotificationWithOutboxOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openDefinitionTestDB(t)
	const tenantID = "space-approval-test"
	execDefinition(t, db, `INSERT INTO tenants (id,slug,name) VALUES ($1,$1,$1)`, tenantID)
	owner := seedDefinitionMember(t, db, tenantID, "owner")
	reviewer := seedDefinitionMember(t, db, tenantID, "reviewer")
	applicant := seedDefinitionMember(t, db, tenantID, "applicant")
	outsider := seedDefinitionMember(t, db, tenantID, "outsider")
	service := definition.NewService(platformdb.NewTxManager(db), definition.WithNotificationWriter(notificationfixture.Writer()))

	space, err := service.CreateSpace(ctx, owner, "Approval workspace")
	mustDefinition(t, err)
	_, err = service.SetSpaceMember(ctx, owner, space.ID, reviewer.MemberID(), "member")
	mustDefinition(t, err)
	policy, err := service.SpaceAccessPolicy(ctx, owner, space.ID)
	mustDefinition(t, err)
	_, err = service.ReplaceSpaceAccessPolicy(ctx, owner, space.ID, definitionbiz.ReplaceSpaceAccessPolicyInput{
		ExpectedRevision: policy.Revision, ApproverMemberIDs: []string{reviewer.MemberID()},
	})
	mustDefinition(t, err)

	submit := definitionbiz.SubmitSpaceAccessRequestInput{Reason: "Private approval reason"}
	execDefinition(t, db, `ALTER TABLE space_event_outbox ADD CONSTRAINT reject_definition_access_submission
		CHECK (event_type <> 'space.access_request_submitted') NOT VALID`)
	if _, err := service.SubmitSpaceAccessRequest(ctx, applicant, space.ID, "request-access", submit); err == nil {
		t.Fatal("submission succeeded after its outbox insert was rejected")
	}
	var leakedRows int
	mustDefinition(t, db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM space_access_requests WHERE (tenant_id,space_id)=($1,$2)) +
		(SELECT count(*) FROM space_access_request_recipients WHERE (tenant_id,space_id)=($1,$2)) +
		(SELECT count(*) FROM member_space_access_notifications WHERE (tenant_id,space_id)=($1,$2)) +
		(SELECT count(*) FROM member_notifications WHERE tenant_id=$1)`, tenantID, space.ID).Scan(&leakedRows))
	if leakedRows != 0 {
		t.Fatalf("failed submission left %d request, recipient, or notification rows", leakedRows)
	}
	execDefinition(t, db, `ALTER TABLE space_event_outbox DROP CONSTRAINT reject_definition_access_submission`)

	request, err := service.SubmitSpaceAccessRequest(ctx, applicant, space.ID, "request-access", submit)
	mustDefinition(t, err)
	replayedRequest, err := service.SubmitSpaceAccessRequest(ctx, applicant, space.ID, "request-access", submit)
	mustDefinition(t, err)
	if request.ID != replayedRequest.ID {
		t.Fatalf("request idempotency replay returned %q, want %q", replayedRequest.ID, request.ID)
	}
	_, err = service.SpaceAccessRequestDetail(ctx, outsider, space.ID, request.ID)
	domainErr, ok := errs.As(err)
	if !ok || domainErr.Status != http.StatusNotFound || domainErr.Code != "space_access_request_not_found" {
		t.Fatalf("outsider detail error = %v, want concealed denial", err)
	}
	review, err := service.SpaceAccessRequests(ctx, reviewer, space.ID, definitionbiz.SpaceAccessRequestQuery{View: "review"})
	mustDefinition(t, err)
	if len(review.Items) != 1 || review.Items[0].ID != request.ID || review.Items[0].Status != "pending" {
		t.Fatalf("review page does not contain pending request: %+v", review)
	}

	notifications := func(memberID, kind string) int {
		t.Helper()
		var count int
		err := db.QueryRowContext(ctx, `SELECT count(*) FROM member_space_access_notifications
			WHERE (tenant_id,space_id,request_id,recipient_member_id,kind)=($1,$2,$3,$4,$5)`,
			tenantID, space.ID, request.ID, memberID, kind).Scan(&count)
		mustDefinition(t, err)
		return count
	}
	if notifications(reviewer.MemberID(), "space_access_review") != 1 {
		t.Fatal("submission did not produce exactly one review notification")
	}
	checkNotificationTime := func(kind string, want time.Time) {
		t.Helper()
		var createdAt, latestAt time.Time
		mustDefinition(t, db.QueryRowContext(ctx, `SELECT header.created_at, header.latest_at
			FROM member_notifications header JOIN member_space_access_notifications detail
			ON (header.tenant_id,header.id)=(detail.tenant_id,detail.notification_id)
			WHERE (detail.tenant_id,detail.space_id,detail.request_id,detail.kind)=($1,$2,$3,$4)`,
			tenantID, space.ID, request.ID, kind).Scan(&createdAt, &latestAt))
		if !createdAt.Equal(want) || !latestAt.Equal(want) {
			t.Fatalf("%s timestamps = %v, %v, want %v", kind, createdAt, latestAt, want)
		}
	}
	checkNotificationTime("space_access_review", request.CreatedAt)

	execDefinition(t, db, `ALTER TABLE space_event_outbox ADD CONSTRAINT reject_definition_access_decision
		CHECK (event_type <> 'space.access_request_decided') NOT VALID`)
	approve := definitionbiz.DecideSpaceAccessRequestInput{Decision: "approve"}
	if _, err := service.DecideSpaceAccessRequest(ctx, reviewer, space.ID, request.ID, approve); err == nil {
		t.Fatal("approval succeeded after its outbox insert was rejected")
	}
	detail, err := service.SpaceAccessRequestDetail(ctx, applicant, space.ID, request.ID)
	mustDefinition(t, err)
	if detail.Status != "pending" || notifications(applicant.MemberID(), "space_access_result") != 0 {
		t.Fatalf("failed approval changed the request or notified its applicant: %+v", detail)
	}
	_, err = service.SpaceMembers(ctx, applicant, space.ID)
	domainErr, ok = errs.As(err)
	if !ok || domainErr.Status != http.StatusNotFound {
		t.Fatalf("failed approval granted the applicant space access: %v", err)
	}

	execDefinition(t, db, `ALTER TABLE space_event_outbox DROP CONSTRAINT reject_definition_access_decision`)
	for range 2 {
		decision, err := service.DecideSpaceAccessRequest(ctx, reviewer, space.ID, request.ID, approve)
		mustDefinition(t, err)
		if decision.ID != request.ID || decision.Status != "approved" || decision.DecidedByMemberID != reviewer.MemberID() {
			t.Fatalf("approval or replay returned an unexpected decision: %+v", decision)
		}
		checkNotificationTime("space_access_result", *decision.DecidedAt)
	}
	_, err = service.SpaceMembers(ctx, applicant, space.ID)
	mustDefinition(t, err)
	if notifications(applicant.MemberID(), "space_access_result") != 1 {
		t.Fatal("successful approval or its retry changed the result notification count")
	}

	var auditCount, outboxCount int
	err = db.QueryRowContext(ctx, `SELECT
		(SELECT count(*) FROM space_audit_events WHERE (tenant_id,space_id,event_type,resource_id)=($1,$2,'space.access_request_decided',$3)),
		(SELECT count(*) FROM space_event_outbox WHERE (tenant_id,space_id,event_type,payload->'resource'->>'id')=($1,$2,'space.access_request_decided',$3))`,
		tenantID, space.ID, request.ID).Scan(&auditCount, &outboxCount)
	mustDefinition(t, err)
	if auditCount != 1 || outboxCount != 1 {
		t.Fatalf("approval audit rows = %d and outbox rows = %d, want one of each", auditCount, outboxCount)
	}
}
