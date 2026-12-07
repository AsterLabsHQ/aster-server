package review

import (
	"encoding/base64"
	"encoding/json"
	"net/http"
	"testing"
	"time"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/platform/errs"
)

const (
	unitTestRecordID      = "01961409-0ed9-720a-902a-100000000001"
	unitTestDeliverableID = "01961409-0ed9-720a-902a-100000000002"
	unitTestRevision      = RecordNodeRevision("4141414141414141414141414141414141414141414141414141414141414141")
)

func TestReviewValidationGuards(t *testing.T) {
	ctx := t.Context()
	memberSubject, err := authz.NewMemberSubject("tenant", "member")
	if err != nil {
		t.Fatal(err)
	}
	appSubject, err := authz.NewInstallationSubject("tenant", "app", "inst")
	if err != nil {
		t.Fatal(err)
	}
	member := Actor{Subject: memberSubject, RequestID: "req-1"}
	app := Actor{Subject: appSubject, RequestID: "req-2"}
	svc := NewService(nil, Collaborators{})

	requireErr := func(t *testing.T, err error, status int, code string) {
		t.Helper()
		domain, ok := errs.As(err)
		if !ok || domain.Status != status || domain.Code != code {
			t.Fatalf("got error %v, want %d %s", err, status, code)
		}
	}

	_, err = svc.TrimRecordReviewElement(ctx, member, "proj", unitTestRecordID, "review", TrimRecordReviewElementInput{
		Revision: unitTestRevision, Attempt: 1, DeliverableID: "not-a-uuid",
	})
	requireErr(t, err, http.StatusBadRequest, "invalid_review_element_record")

	_, err = svc.TrimRecordReviewElement(ctx, app, "proj", unitTestRecordID, "review", TrimRecordReviewElementInput{
		Revision: unitTestRevision, Attempt: 1, DeliverableID: unitTestDeliverableID,
	})
	requireErr(t, err, http.StatusForbidden, "application_operation_forbidden")

	_, err = svc.AddRecordReviewElement(ctx, member, "proj", unitTestRecordID, "review", AddRecordReviewElementInput{
		Revision: unitTestRevision, Attempt: 1, ElementKey: "bad/key",
	})
	requireErr(t, err, http.StatusBadRequest, "invalid_review_element_key")

	_, err = svc.AddRecordReviewElement(ctx, member, "proj", unitTestRecordID, "review", AddRecordReviewElementInput{
		Revision: "short", Attempt: 1, ElementKey: "checklist",
	})
	requireErr(t, err, http.StatusBadRequest, "invalid_review_element_action")

	_, err = svc.RaiseRecordReviewIssue(ctx, app, "proj", unitTestRecordID, "review", RaiseRecordReviewIssueInput{
		Revision: unitTestRevision, Attempt: 1, Title: "Finding",
	})
	requireErr(t, err, http.StatusForbidden, "application_operation_forbidden")

	_, err = svc.RaiseRecordReviewIssue(ctx, member, "proj", unitTestRecordID, "review", RaiseRecordReviewIssueInput{
		Revision: unitTestRevision, Attempt: 0, Title: "Finding",
	})
	requireErr(t, err, http.StatusBadRequest, "invalid_review_issue")

	_, err = svc.RecordReviewIssues(ctx, member, "proj", "legacy-id", "review", 1, RecordReviewIssueQuery{})
	requireErr(t, err, http.StatusBadRequest, "invalid_review_issue_query")

	_, err = svc.RecordReviewIssues(ctx, member, "proj", unitTestRecordID, "review", 1, RecordReviewIssueQuery{Limit: 101})
	requireErr(t, err, http.StatusBadRequest, "invalid_limit")

	_, err = svc.RecordReviewIssues(ctx, member, "proj", unitTestRecordID, "review", 1, RecordReviewIssueQuery{Cursor: "not-base64!!!"})
	requireErr(t, err, http.StatusBadRequest, "invalid_cursor")
}

func TestReviewIssueCursorScopeBinding(t *testing.T) {
	now := time.Date(2026, 12, 7, 1, 2, 3, 0, time.UTC)
	raw, err := json.Marshal(reviewIssueCursor{Scope: "scope-a", At: &now, ID: unitTestDeliverableID})
	if err != nil {
		t.Fatal(err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(raw)

	pos, err := decodeReviewIssueCursor(encoded, "scope-a")
	if err != nil || pos.ID != unitTestDeliverableID || !pos.At.Equal(now) {
		t.Fatalf("unexpected decoded cursor: %+v, %v", pos, err)
	}
	if _, err := decodeReviewIssueCursor(encoded, "scope-b"); !errs.HasCode(err, "invalid_cursor") {
		t.Fatalf("cross-scope cursor should fail with invalid_cursor, got %v", err)
	}
}
