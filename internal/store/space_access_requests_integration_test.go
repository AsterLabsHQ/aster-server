package store_test

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"ones.local/backend/internal/store"
	"ones.local/backend/internal/testworld/definitionfixture"
)

func TestSpaceAccessRequestsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reviewer := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	applicant := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	another := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	foreign := permissionGroupFixture(t, db, repo, owner)
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "访问审批")
	must(t, err)
	otherSpace, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "另外一个空间")
	must(t, err)
	project, err := definitionServiceForTest(repo).CreateProject(ctx, definitionActorForTest(owner), store.CreateProjectInput{Name: "仍由项目成员授权", SpaceID: space.ID})
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, reviewer.MemberID, "member")
	must(t, err)

	policy, err := definitionServiceForTest(repo).SpaceAccessPolicy(ctx, definitionActorForTest(owner), space.ID)
	must(t, err)
	if policy.Revision != 1 || !slices.Equal(policy.ApproverMemberIDs, []string{owner.MemberID}) {
		t.Fatalf("new space has no creator approver: %+v", policy)
	}
	legacy, err := definitionServiceForTest(repo).SpaceAccessPolicy(ctx, definitionActorForTest(owner), store.DemoProjectID)
	must(t, err)
	if legacy.Revision != 0 || len(legacy.ApproverMemberIDs) != 0 || legacy.ApproverMemberIDs == nil {
		t.Fatalf("existing space inferred a creator or omitted the empty list: %+v", legacy)
	}
	_, err = definitionServiceForTest(repo).ReplaceSpaceAccessPolicy(ctx, definitionActorForTest(reviewer), space.ID, definitionfixture.ReplaceSpaceAccessPolicyInput{
		ExpectedRevision: policy.Revision, ApproverMemberIDs: []string{reviewer.MemberID},
	})
	requireStatus(t, err, http.StatusForbidden)
	_, err = definitionServiceForTest(repo).ReplaceSpaceAccessPolicy(ctx, definitionActorForTest(owner), space.ID, definitionfixture.ReplaceSpaceAccessPolicyInput{
		ExpectedRevision: policy.Revision, ApproverMemberIDs: []string{applicant.MemberID},
	})
	requireStatus(t, err, http.StatusBadRequest)

	requestInput := definitionfixture.SubmitSpaceAccessRequestInput{Reason: "  reason-private-marker  "}
	_, err = definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(store.Principal{TenantID: owner.TenantID, AppID: "app"}), space.ID, "app-key", requestInput)
	requireStatus(t, err, http.StatusForbidden)
	_, err = definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(foreign), space.ID, "outside", requestInput)
	requireStatus(t, err, http.StatusNotFound)
	_, err = definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(applicant), store.DemoProjectID, "legacy", requestInput)
	requireStatus(t, err, http.StatusNotFound)
	_, err = definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(reviewer), space.ID, "already-member", requestInput)
	requireStatus(t, err, http.StatusConflict)

	// Concurrent retries are the same command and must produce one state and event.
	var results [2]definitionfixture.SpaceAccessRequest
	var resultErrors [2]error
	var concurrent sync.WaitGroup
	for i := range results {
		concurrent.Go(func() {
			results[i], resultErrors[i] = definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(applicant), space.ID, "first-key", requestInput)
		})
	}
	concurrent.Wait()
	for _, err := range resultErrors {
		must(t, err)
	}
	first := results[0]
	if first.ID == "" || first.ID != results[1].ID || first.Status != "pending" || first.Reason != "reason-private-marker" {
		t.Fatalf("concurrent retry did not return the same submission: %+v", results)
	}
	reasonChanged := definitionfixture.SubmitSpaceAccessRequestInput{Reason: "different reason"}
	_, err = definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(applicant), space.ID, "first-key", reasonChanged)
	requireStatus(t, err, http.StatusConflict)
	_, err = definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(applicant), space.ID, "no-replacement", reasonChanged)
	requireStatus(t, err, http.StatusConflict)
	reasonChanged.ReplacesRequestID = first.ID
	replacement, err := definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(applicant), space.ID, "replacement-key", reasonChanged)
	must(t, err)
	if replacement.ID == first.ID || replacement.ReplacesRequestID != first.ID || replacement.Status != "pending" {
		t.Fatalf("reattempt did not link a distinct pending request: %+v", replacement)
	}
	replayed, err := definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(applicant), space.ID, "first-key", requestInput)
	must(t, err)
	if replayed.ID != first.ID || replayed.Status != "superseded" {
		t.Fatalf("retry after supersession manufactured a new request: %+v", replayed)
	}
	_, err = definitionServiceForTest(repo).DecideSpaceAccessRequest(ctx, definitionActorForTest(owner), space.ID, first.ID, definitionfixture.DecideSpaceAccessRequestInput{Decision: "approve"})
	requireStatus(t, err, http.StatusConflict)

	policy, err = definitionServiceForTest(repo).ReplaceSpaceAccessPolicy(ctx, definitionActorForTest(owner), space.ID, definitionfixture.ReplaceSpaceAccessPolicyInput{
		ExpectedRevision: policy.Revision, ApproverMemberIDs: []string{reviewer.MemberID},
	})
	must(t, err)
	_, err = definitionServiceForTest(repo).ReplaceSpaceAccessPolicy(ctx, definitionActorForTest(owner), space.ID, definitionfixture.ReplaceSpaceAccessPolicyInput{
		ExpectedRevision: policy.Revision - 1, ApproverMemberIDs: []string{owner.MemberID},
	})
	requireStatus(t, err, http.StatusConflict)
	var snapshotted string
	err = db.QueryRowContext(ctx, `SELECT member_id FROM space_access_request_recipients
		WHERE (tenant_id,space_id,request_id)=($1,$2,$3)`, owner.TenantID, space.ID, replacement.ID).Scan(&snapshotted)
	must(t, err)
	if snapshotted != owner.MemberID {
		t.Fatalf("policy edit rewrote the original notification recipient: %s", snapshotted)
	}
	_, err = definitionServiceForTest(repo).DecideSpaceAccessRequest(ctx, definitionActorForTest(owner), space.ID, replacement.ID, definitionfixture.DecideSpaceAccessRequestInput{Decision: "reject"})
	if err == nil {
		t.Fatal("removed approver still decided a request")
	}
	_, err = definitionServiceForTest(repo).SpaceAudit(ctx, definitionActorForTest(reviewer), space.ID, store.SpaceAuditQuery{})
	requireStatus(t, err, http.StatusForbidden)
	list := func(actor store.Principal, spaceID string, query definitionfixture.SpaceAccessRequestQuery) definitionfixture.SpaceAccessRequestPage {
		t.Helper()
		page, err := definitionServiceForTest(repo).SpaceAccessRequests(ctx, definitionActorForTest(actor), spaceID, query)
		must(t, err)
		return page
	}
	reviewPage := list(reviewer, space.ID, definitionfixture.SpaceAccessRequestQuery{View: "review"})
	if len(reviewPage.Items) != 1 || reviewPage.Items[0].ID != replacement.ID {
		t.Fatalf("pending review should reflect current policy and request state: %+v", reviewPage)
	}
	ownPage := list(applicant, space.ID, definitionfixture.SpaceAccessRequestQuery{Limit: 1})
	if len(ownPage.Items) != 1 || ownPage.Items[0].ID != replacement.ID || ownPage.NextCursor == "" {
		t.Fatalf("applicant did not receive a scoped continuation: %+v", ownPage)
	}
	secondPage := list(applicant, space.ID, definitionfixture.SpaceAccessRequestQuery{Limit: 1, Cursor: ownPage.NextCursor})
	if len(secondPage.Items) != 1 || secondPage.Items[0].ID != first.ID || secondPage.NextCursor != "" {
		t.Fatalf("applicant continuation repeated or omitted history: %+v", secondPage)
	}
	_, err = definitionServiceForTest(repo).SpaceAccessRequests(ctx, definitionActorForTest(another), space.ID, definitionfixture.SpaceAccessRequestQuery{Cursor: ownPage.NextCursor})
	requireStatus(t, err, http.StatusBadRequest)
	_, err = definitionServiceForTest(repo).SpaceAccessRequests(ctx, definitionActorForTest(applicant), otherSpace.ID, definitionfixture.SpaceAccessRequestQuery{Cursor: ownPage.NextCursor})
	requireStatus(t, err, http.StatusBadRequest)
	if page := list(another, space.ID, definitionfixture.SpaceAccessRequestQuery{}); len(page.Items) != 0 {
		t.Fatalf("applicant saw another member's requests: %+v", page)
	}

	reject := definitionfixture.DecideSpaceAccessRequestInput{Decision: "reject"}
	rejected, err := definitionServiceForTest(repo).DecideSpaceAccessRequest(ctx, definitionActorForTest(reviewer), space.ID, replacement.ID, reject)
	must(t, err)
	replayed, err = definitionServiceForTest(repo).DecideSpaceAccessRequest(ctx, definitionActorForTest(reviewer), space.ID, replacement.ID, reject)
	must(t, err)
	if rejected.Status != "rejected" || rejected.DecidedAt == nil || rejected.DecidedByMemberID != reviewer.MemberID || replayed.ID != rejected.ID {
		t.Fatalf("rejection did not persist and replay its original decision: %+v %+v", rejected, replayed)
	}
	last, err := definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(applicant), space.ID, "another-attempt", requestInput)
	must(t, err)
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox ADD CONSTRAINT reject_test_access_decision CHECK
		(event_type <> 'space.access_request_decided') NOT VALID`)
	must(t, err)
	approve := definitionfixture.DecideSpaceAccessRequestInput{Decision: "approve"}
	if _, err := definitionServiceForTest(repo).DecideSpaceAccessRequest(ctx, definitionActorForTest(reviewer), space.ID, last.ID, approve); err == nil {
		t.Fatal("approval succeeded when the audit outbox write failed")
	}
	_, err = definitionServiceForTest(repo).SpaceMembers(ctx, definitionActorForTest(applicant), space.ID)
	requireStatus(t, err, http.StatusNotFound)
	if page := list(applicant, space.ID, definitionfixture.SpaceAccessRequestQuery{Status: "pending"}); len(page.Items) != 1 || page.Items[0].ID != last.ID {
		t.Fatalf("failed atomic approval lost its pending request: %+v", page)
	}
	_, err = db.ExecContext(ctx, `ALTER TABLE space_event_outbox DROP CONSTRAINT reject_test_access_decision`)
	must(t, err)
	accepted, err := definitionServiceForTest(repo).DecideSpaceAccessRequest(ctx, definitionActorForTest(reviewer), space.ID, last.ID, approve)
	must(t, err)
	replayed, err = definitionServiceForTest(repo).DecideSpaceAccessRequest(ctx, definitionActorForTest(reviewer), space.ID, last.ID, approve)
	must(t, err)
	if accepted.Status != "approved" || replayed.ID != accepted.ID {
		t.Fatalf("approval changed on retry: %+v %+v", accepted, replayed)
	}
	members, err := definitionServiceForTest(repo).SpaceMembers(ctx, definitionActorForTest(applicant), space.ID)
	must(t, err)
	if !slices.ContainsFunc(members, func(member definitionfixture.SpaceMember) bool {
		return member.ID == applicant.MemberID && member.Role == "member"
	}) {
		t.Fatalf("approval failed to add ordinary space membership: %+v", members)
	}
	_, err = readWorkItemWorkspace(repo, ctx, applicant, project.ID)
	requireStatus(t, err, http.StatusNotFound)

	log, err := definitionServiceForTest(repo).SpaceAudit(ctx, definitionActorForTest(owner), space.ID, store.SpaceAuditQuery{})
	must(t, err)
	counts := map[string]int{}
	for _, entry := range log.Items {
		counts[entry.Type]++
		if !strings.HasPrefix(entry.Type, "space.access_") {
			continue
		}
		detail, err := definitionServiceForTest(repo).SpaceAuditEvent(ctx, definitionActorForTest(owner), space.ID, entry.ID)
		must(t, err)
		body, err := json.Marshal(detail.Details)
		must(t, err)
		if strings.Contains(string(body), "reason-private-marker") || strings.Contains(string(body), "different reason") || strings.Contains(string(body), "first-key") {
			t.Fatalf("configuration log leaked confidential request data: %s", body)
		}
	}
	if counts["space.access_policy_updated"] != 1 || counts["space.access_request_submitted"] != 3 ||
		counts["space.access_request_superseded"] != 1 || counts["space.access_request_decided"] != 2 ||
		counts["space.membership_updated"] != 2 {
		t.Fatalf("missing or duplicate access audit records: %+v", counts)
	}
	var leaked int
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM space_event_outbox
		WHERE (tenant_id,space_id)=($1,$2) AND (payload::text LIKE '%reason-private-marker%'
			OR payload::text LIKE '%different reason%' OR payload::text LIKE '%first-key%')`,
		owner.TenantID, space.ID).Scan(&leaked)
	must(t, err)
	if leaked != 0 {
		t.Fatalf("outbox exposed confidential application information in %d records", leaked)
	}

	pending, err := definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(another), space.ID, "await-review", requestInput)
	must(t, err)
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(owner), owner.RequestID, reviewer.MemberID, false)
	must(t, err)
	_, err = definitionServiceForTest(repo).DecideSpaceAccessRequest(ctx, definitionActorForTest(reviewer), space.ID, pending.ID, approve)
	if err == nil {
		t.Fatal("disabled tenant member retained decision authority")
	}
	_, err = definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(another), space.ID, "no-approvers", definitionfixture.SubmitSpaceAccessRequestInput{
		Reason: requestInput.Reason, ReplacesRequestID: pending.ID,
	})
	requireStatus(t, err, http.StatusNotFound)
	if page := list(another, space.ID, definitionfixture.SpaceAccessRequestQuery{}); len(page.Items) != 1 || page.Items[0].ID != pending.ID {
		t.Fatalf("closing submissions erased the applicant's receipt: %+v", page)
	}
}

func TestSpaceAccessDecisionConcurrencyOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := newDefinitionTestStore(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	reviewer := store.Principal{TenantID: owner.TenantID, MemberID: "chen"}
	applicant := store.Principal{TenantID: owner.TenantID, MemberID: "lin"}
	promoted := store.Principal{TenantID: owner.TenantID, MemberID: "zhou"}
	must(t, identityServiceForTest(repo).GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	space, err := definitionServiceForTest(repo).CreateSpace(ctx, definitionActorForTest(owner), "并发审批空间")
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, reviewer.MemberID, "member")
	must(t, err)
	_, err = definitionServiceForTest(repo).ReplaceSpaceAccessPolicy(ctx, definitionActorForTest(owner), space.ID, definitionfixture.ReplaceSpaceAccessPolicyInput{
		ExpectedRevision: 1, ApproverMemberIDs: []string{owner.MemberID, reviewer.MemberID},
	})
	must(t, err)
	request := definitionfixture.SubmitSpaceAccessRequestInput{Reason: "确认共享需求"}
	approve := definitionfixture.DecideSpaceAccessRequestInput{Decision: "approve"}
	reject := definitionfixture.DecideSpaceAccessRequestInput{Decision: "reject"}
	beforeDisable, err := definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(applicant), space.ID, "before-disable", request)
	must(t, err)
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(owner), owner.RequestID, applicant.MemberID, false)
	must(t, err)
	_, err = definitionServiceForTest(repo).DecideSpaceAccessRequest(ctx, definitionActorForTest(reviewer), space.ID, beforeDisable.ID, approve)
	requireDomainError(t, err, http.StatusConflict, "space_access_request_applicant_inactive")
	_, err = definitionServiceForTest(repo).DecideSpaceAccessRequest(ctx, definitionActorForTest(reviewer), space.ID, beforeDisable.ID, reject)
	must(t, err)
	_, err = identityServiceForTest(repo).SetTenantMemberActive(ctx, identitySubjectForTest(owner), owner.RequestID, applicant.MemberID, true)
	must(t, err)

	pending, err := definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(applicant), space.ID, "competing-decisions", request)
	must(t, err)
	competing := []struct {
		actor store.Principal
		input definitionfixture.DecideSpaceAccessRequestInput
	}{{owner, approve}, {reviewer, reject}}
	type outcome struct {
		request definitionfixture.SpaceAccessRequest
		err     error
	}
	outcomes := make(chan outcome, len(competing))
	for _, command := range competing {
		go func() {
			request, err := definitionServiceForTest(repo).DecideSpaceAccessRequest(ctx, definitionActorForTest(command.actor), space.ID, pending.ID, command.input)
			outcomes <- outcome{request: request, err: err}
		}()
	}
	var winner definitionfixture.SpaceAccessRequest
	var conflicts int
	for range competing {
		outcome := <-outcomes
		if outcome.err != nil {
			requireDomainError(t, outcome.err, http.StatusConflict, "space_access_request_decision_conflict")
			conflicts++
			continue
		}
		winner = outcome.request
	}
	if conflicts != 1 || winner.ID != pending.ID || winner.DecidedAt == nil {
		t.Fatalf("competing commands did not produce one terminal outcome: %+v, conflicts=%d", winner, conflicts)
	}
	members, err := definitionServiceForTest(repo).SpaceMembers(ctx, definitionActorForTest(owner), space.ID)
	must(t, err)
	joined := slices.ContainsFunc(members, func(member definitionfixture.SpaceMember) bool { return member.ID == applicant.MemberID })
	if joined != (winner.Status == "approved") {
		t.Fatalf("space access disagrees with the single decision: %+v", winner)
	}
	var receipts int
	err = db.QueryRowContext(ctx, `SELECT count(*) FROM space_event_outbox WHERE (tenant_id,space_id,event_type)=($1,$2,'space.access_request_decided')
		AND payload->'resource'->>'id'=$3`, owner.TenantID, space.ID, pending.ID).Scan(&receipts)
	must(t, err)
	if receipts != 1 {
		t.Fatalf("competing decisions emitted %d receipts", receipts)
	}

	stalePermission, err := definitionServiceForTest(repo).SubmitSpaceAccessRequest(ctx, definitionActorForTest(promoted), space.ID, "will-be-promoted", request)
	must(t, err)
	_, err = definitionServiceForTest(repo).SetSpaceMember(ctx, definitionActorForTest(owner), space.ID, promoted.MemberID, "admin")
	must(t, err)
	_, err = definitionServiceForTest(repo).DecideSpaceAccessRequest(ctx, definitionActorForTest(reviewer), space.ID, stalePermission.ID, approve)
	must(t, err)
	if _, err := definitionServiceForTest(repo).SpaceAccessPolicy(ctx, definitionActorForTest(promoted), space.ID); err != nil {
		t.Fatalf("approval downgraded an existing administrator: %v", err)
	}
}
