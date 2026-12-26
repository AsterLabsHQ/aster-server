package definition

import (
	"strings"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
)

func TestProjectAccessScope(t *testing.T) {
	for _, tc := range []struct {
		scope                    ProjectAccessScope
		visible, review, request bool
	}{
		{ProjectAccessScope{Enabled: true}, false, false, false},
		{ProjectAccessScope{SpaceRole: "member"}, false, false, false},
		{ProjectAccessScope{SpaceRole: "member", HasHistory: true}, true, false, false},
		{ProjectAccessScope{HasHistory: true}, false, false, false},
		{ProjectAccessScope{SpaceRole: "member", Enabled: true}, true, false, true},
		{ProjectAccessScope{SpaceRole: "member", Enabled: true, NoReviewer: true}, false, false, false},
		{ProjectAccessScope{SpaceRole: "member", Enabled: true, HasHistory: true, NoReviewer: true}, true, false, false},
		{ProjectAccessScope{SpaceRole: "member", Enabled: true, PendingRequestID: "r"}, true, false, false},
		{ProjectAccessScope{SpaceRole: "admin", Enabled: true}, true, true, true},
		{ProjectAccessScope{ProjectRole: "viewer", SpaceRole: "member", Enabled: true}, true, false, false},
		{ProjectAccessScope{ProjectRole: "editor", SpaceRole: "admin"}, true, true, false},
		{ProjectAccessScope{ProjectRole: "admin"}, true, true, false},
	} {
		if tc.scope.Visible() != tc.visible || tc.scope.Reviewer() != tc.review || (tc.scope.CheckSubmission() == nil) != tc.request {
			t.Errorf("wrong project access rights for %+v", tc.scope)
		}
	}
}

func TestProjectAccessSubmission(t *testing.T) {
	for _, input := range []SubmitProjectAccessRequestInput{
		{}, {RequestedRole: "admin"}, {RequestedRole: " viewer"},
		{RequestedRole: "viewer", Reason: "a\x00b"}, {RequestedRole: "viewer", Reason: "\xff"},
		{RequestedRole: "editor", Reason: strings.Repeat("字", 501)},
	} {
		if _, err := input.Normalize("key"); !errs.HasCode(err, "invalid_project_access_request") {
			t.Errorf("accepted invalid input %+v: %v", input, err)
		}
	}
	input := SubmitProjectAccessRequestInput{RequestedRole: "viewer", Reason: "  " + strings.Repeat("字", 500) + " "}
	if _, err := input.Normalize(""); !errs.HasCode(err, "invalid_idempotency_key") {
		t.Fatal("accepted empty key")
	}
	normalized, err := input.Normalize("key")
	if err != nil || normalized.Reason != strings.Repeat("字", 500) {
		t.Fatalf("normalization: %+v %v", normalized, err)
	}
	existing := ProjectAccessRequest{RequestedRole: "viewer", Reason: normalized.Reason, Status: "rejected", DecidedByMemberID: "private", DecidedByName: "private"}
	retry, err := normalized.Replay(existing)
	if err != nil || retry.DecidedByName != "" || retry.DecidedByMemberID != "" || retry.Status != "rejected" {
		t.Fatalf("unsafe replay: %+v %v", retry, err)
	}
	normalized.RequestedRole = "editor"
	if _, err := normalized.Replay(existing); !errs.HasCode(err, "idempotency_conflict") {
		t.Fatalf("role change reused a key: %v", err)
	}
}

func TestProjectAccessDecision(t *testing.T) {
	pending := ProjectAccessRequest{ApplicantMemberID: "me", Revision: 1, RequestedRole: "editor", Status: "pending"}
	for _, tc := range []struct {
		decision, grant, reviewer string
		eligible                  bool
		revision                  int64
		code                      string
	}{
		{"approve", "", "me", true, 1, "project_access_request_self_review"},
		{"reject", "", "me", true, 1, "project_access_request_self_review"},
		{"approve", "", "other", false, 1, "project_access_request_applicant_inactive"},
		{"approve", "admin", "other", true, 1, "invalid_project_access_request_decision"},
		{"reject", "viewer", "other", true, 1, "invalid_project_access_request_decision"},
		{"unknown", "", "other", true, 1, "invalid_project_access_request_decision"},
		{"approve", "", "other", true, 2, "stale_project_access_request"},
		{"reject", "", "other", true, 0, "invalid_revision"},
	} {
		input := DecideProjectAccessRequestInput{Decision: tc.decision, GrantedRole: tc.grant, ExpectedRevision: tc.revision}
		if _, err := input.Decide(pending, tc.reviewer, tc.eligible); !errs.HasCode(err, tc.code) {
			t.Errorf("%+v: %v", tc, err)
		}
	}
	approve := DecideProjectAccessRequestInput{Decision: "approve", ExpectedRevision: 1}
	first, err := approve.Decide(pending, "reviewer", true)
	if err != nil || first.Status != "approved" || first.GrantedRole != "editor" || first.Revision != 2 {
		t.Fatalf("approval: %+v %v", first, err)
	}
	if retry, err := approve.Decide(first, "reviewer", false); err != nil || retry != first {
		t.Fatalf("retry granted access again: %+v %v", retry, err)
	}
	if _, err := approve.Decide(first, "other", true); !errs.HasCode(err, "stale_project_access_request") {
		t.Fatalf("another reviewer reused an approval: %v", err)
	}
	approve.GrantedRole = "viewer"
	if _, err := approve.Decide(first, "reviewer", true); !errs.HasCode(err, "stale_project_access_request") {
		t.Fatalf("different grant reused an approval: %v", err)
	}
	if second, err := approve.Decide(pending, "reviewer", true); err != nil || second.GrantedRole != "viewer" || second.RequestedRole != "editor" {
		t.Fatalf("override: %+v %v", second, err)
	}
	reject := DecideProjectAccessRequestInput{Decision: "reject", ExpectedRevision: 1}
	if denied, err := reject.Decide(pending, "reviewer", false); err != nil || denied.Status != "rejected" || denied.GrantedRole != "" {
		t.Fatalf("rejection: %+v %v", denied, err)
	}
	withdraw := WithdrawProjectAccessRequestInput{ExpectedRevision: 1}
	if _, err := withdraw.Withdraw(pending, "other"); !errs.HasCode(err, "project_not_found") {
		t.Fatalf("foreign withdrawal: %v", err)
	}
	if _, err := withdraw.Withdraw(first, "me"); !errs.HasCode(err, "stale_project_access_request") {
		t.Fatalf("withdrew approval: %v", err)
	}
	withdrawn, err := withdraw.Withdraw(pending, "me")
	if err != nil || withdrawn.Status != "withdrawn" || withdrawn.Revision != 2 {
		t.Fatalf("withdrawal: %+v %v", withdrawn, err)
	}
	if retry, err := withdraw.Withdraw(withdrawn, "me"); err != nil || retry != withdrawn {
		t.Fatalf("withdrawal replay: %+v %v", retry, err)
	}
	if _, err := approve.Decide(withdrawn, "reviewer", true); !errs.HasCode(err, "stale_project_access_request") {
		t.Fatalf("approved withdrawal: %v", err)
	}
}
