package server_test

import (
	"encoding/json"
	"net/http"
	"reflect"
	"testing"
	"time"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestAuthorizationRecordCommentIdempotencyIsParentScopedOnPostgres(t *testing.T) {
	const key = "same-comment-key"
	observe := func(t *testing.T, previousReceipt bool) workitembiz.RecordComment {
		t.Helper()
		world := newAuthzWorkItemWorld(t)
		oldParent := world.ticket("后来限制的工作项", "旧记录说明", "1", false)
		visibleParent := world.ticket("当前可访问的工作项", "当前记录说明", "2", false)
		path := "/open/v1/projects/" + world.project.ID + "/records/"
		comment := func(parentID, body string) testworld.Query {
			t.Helper()
			request := authzImportJSON(t, http.MethodPost, path+parentID+"/comments", key, workitembiz.CreateRecordCommentInput{Body: body})
			return request.query(world.http, world.reader)
		}
		const body = "相同的评论提交"
		if previousReceipt {
			original := authzImportDecode[workitembiz.RecordComment](t, comment(oldParent.ID, body), http.StatusCreated)
			if original.RecordID != oldParent.ID {
				t.Fatalf("the historical receipt is on the wrong work item: %+v", original)
			}
		}
		authzWorldResult(updateAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, world.project.ID, oldParent.ID, workitemtx.UpdateRecordTxInput{
			Revision: oldParent.Revision, Values: map[string]json.RawMessage{"private-world": json.RawMessage("true")},
		})).require(t)
		authzImportProblem(t, comment(oldParent.ID, body), http.StatusNotFound, "record_not_found")

		probe := comment(visibleParent.ID, body)
		first := captureAuthzWorld(t, "create on the visible parent", probe, http.StatusCreated, 1)
		replay := captureAuthzWorld(t, "replay on the same visible parent", probe, http.StatusCreated, 1)
		if err := testworld.Equal(first, replay); err != nil {
			t.Fatal(err)
		}
		authzImportProblem(t, comment(visibleParent.ID, "同一目标上的不同请求"), http.StatusConflict, "idempotency_conflict")

		var created workitembiz.RecordComment
		if err := json.Unmarshal(first[0].Body, &created); err != nil {
			t.Fatal(err)
		}
		page := authzImportDecode[workitembiz.RecordCommentPage](t, world.get(world.reader, path+visibleParent.ID+"/comments"), http.StatusOK)
		if created.ID == "" || created.RecordID != visibleParent.ID || created.AuthorMemberID != world.editor.MemberID ||
			created.Body != body || created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() ||
			len(page.Items) != 1 || page.Items[0].ID != created.ID {
			t.Fatalf("expected exactly one new comment on the visible parent: created=%+v page=%+v", created, page)
		}

		// Each world uses independently generated record, author, and comment IDs.
		created.ID, created.RecordID, created.AuthorMemberID = "", "", ""
		created.CreatedAt, created.UpdatedAt = time.Time{}, time.Time{}
		return created
	}

	withoutReceipt := observe(t, false)
	withHiddenReceipt := observe(t, true)
	if !reflect.DeepEqual(withoutReceipt, withHiddenReceipt) {
		t.Fatalf("a receipt for an inaccessible parent changed the response: absent=%+v hidden=%+v", withoutReceipt, withHiddenReceipt)
	}
}
