package server_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func actionPolicyCounts(t *testing.T, db *sql.DB, tenantID, projectID string) [4]int {
	t.Helper()
	var result [4]int
	must(t, db.QueryRowContext(t.Context(), `SELECT
		(SELECT count(*) FROM records WHERE (tenant_id,project_id)=($1,$2)),
		(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id)=($1,$2)),
		(SELECT count(*) FROM event_outbox WHERE (tenant_id,project_id)=($1,$2)),
		(SELECT count(*) FROM task_template_applications WHERE (tenant_id,project_id)=($1,$2))`, tenantID, projectID).
		Scan(&result[0], &result[1], &result[2], &result[3]))
	return result
}

func TestRecordCommentsOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	author := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	peer := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	app := testworld.Actor{TenantID: admin.TenantID, AppID: "comment-app", InstallationID: "comment-installation"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "评论验收空间")
	must(t, err)
	release := publishAPITestTemplate(t, world, admin, space.ID, configmodel.ProjectDefinition{
		Revision: 1,
		Types: []configmodel.ProjectWorkItemType{
			{ID: "review", Key: "review", Name: "讨论工作项"},
			{ID: "private", Key: "private", Name: "仅参与者可见", Visibility: "participants"},
		},
	})
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: "评论的权限和生命周期", SpaceID: space.ID}, release)
	must(t, err)
	for _, member := range []struct {
		actor testworld.Actor
		role  string
	}{{author, "editor"}, {peer, "editor"}, {viewer, "viewer"}} {
		_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.actor.MemberID, member.role)
		must(t, err)
	}
	createRecord := func(kind, title string) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title}, "")
		must(t, err)
		return item
	}
	item := createRecord("review", "公开讨论")
	other := createRecord("review", "独立讨论")
	hidden := createRecord("private", "仅内部参与者的讨论")
	workitems := world.WorkItems
	newComment := func(actor testworld.Actor, recordID, body, key string) workitemfixture.RecordComment {
		t.Helper()
		comment, err := workitems.CreateRecordComment(ctx, workItemActorForAPITest(t, actor), project.ID, recordID, workitemfixture.CreateRecordCommentInput{Body: body}, key)
		must(t, err)
		return comment
	}
	getComment := func(actor testworld.Actor, recordID, commentID string) workitemfixture.RecordComment {
		t.Helper()
		comment, err := workitems.RecordComment(ctx, workItemActorForAPITest(t, actor), project.ID, recordID, commentID)
		must(t, err)
		return comment
	}
	list := func(actor testworld.Actor, recordID string, query workitemfixture.RecordPageQuery) workitemfixture.RecordCommentPage {
		t.Helper()
		page, err := workitems.RecordComments(ctx, workItemActorForAPITest(t, actor), project.ID, recordID, query)
		must(t, err)
		return page
	}
	assertItems := func(page workitemfixture.RecordCommentPage, comments ...workitemfixture.RecordComment) {
		t.Helper()
		if page.Items == nil || len(page.Items) != len(comments) {
			t.Fatalf("unexpected comment list: %+v", page)
		}
		for i, comment := range page.Items {
			if comment.ID != comments[i].ID || comment.Revision != comments[i].Revision || comment.Body != comments[i].Body {
				t.Fatalf("wrong order, comment or revision: %+v", page)
			}
		}
	}
	assertRecordRevision := func(record workitemmodel.Record) {
		t.Helper()
		current, err := world.WorkItems.Record(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID)
		must(t, err)
		if current.Revision != record.Revision {
			t.Fatalf("comment operation changed work item revision %d to %d", record.Revision, current.Revision)
		}
	}
	assertItems(list(viewer, item.ID, workitemfixture.RecordPageQuery{}))
	const initialBody, changedBody = "comment-initial-private-body\n逐行说明", "edited-comment-private-body"
	const key = "discussion-retry"
	input := workitemfixture.CreateRecordCommentInput{Body: "  " + initialBody + "  "}
	for _, invalidBody := range []string{" \n ", "control\x00character", strings.Repeat("中", workitemfixture.MaxRecordCommentBodyBytes/3+1)} {
		_, err = workitems.CreateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, workitemfixture.CreateRecordCommentInput{Body: invalidBody}, "")
		requireDomainError(t, err, http.StatusBadRequest, "invalid_record_comment_body")
	}
	_, err = workitems.CreateRecordComment(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, input, key)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	_, err = workitems.CreateRecordComment(ctx, workItemActorForAPITest(t, app), project.ID, item.ID, input, key)
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	_, err = workitems.RecordComments(ctx, workItemActorForAPITest(t, app), project.ID, item.ID, workitemfixture.RecordPageQuery{})
	requireDomainError(t, err, http.StatusForbidden, "application_operation_forbidden")
	privateComment := newComment(admin, hidden.ID, "内部评论", "")
	for _, denied := range []testworld.Actor{author, viewer} {
		_, err = workitems.RecordComments(ctx, workItemActorForAPITest(t, denied), project.ID, hidden.ID, workitemfixture.RecordPageQuery{})
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
		_, err = workitems.RecordComment(ctx, workItemActorForAPITest(t, denied), project.ID, hidden.ID, privateComment.ID)
		requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	}
	_, err = workitems.CreateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, hidden.ID, input, key)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = workitems.UpdateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, hidden.ID, privateComment.ID, workitemfixture.UpdateRecordCommentInput{Body: changedBody, Revision: 1})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	requireDomainError(t, workitems.DeleteRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, hidden.ID, privateComment.ID, 1), http.StatusNotFound, "record_not_found")

	type submitted struct {
		comment workitemfixture.RecordComment
		err     error
	}
	results := make(chan submitted, 2)
	for range 2 {
		go func() {
			comment, err := workitems.CreateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, input, key)
			results <- submitted{comment: comment, err: err}
		}()
	}
	first, retry := <-results, <-results
	must(t, first.err)
	must(t, retry.err)
	comment := first.comment
	id, parseErr := uuid.Parse(comment.ID)
	if parseErr != nil || id == uuid.Nil || id.String() != comment.ID || comment.ID != retry.comment.ID ||
		comment.RecordID != item.ID || comment.AuthorMemberID != author.MemberID || comment.Body != initialBody || comment.Revision != 1 ||
		comment.CreatedAt.IsZero() || !comment.UpdatedAt.Equal(comment.CreatedAt) {
		t.Fatalf("wrong original comment or concurrent retry: %+v / %+v", comment, retry.comment)
	}
	assertItems(list(viewer, item.ID, workitemfixture.RecordPageQuery{}), comment)
	_, err = workitems.CreateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, workitemfixture.CreateRecordCommentInput{Body: changedBody}, key)
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	otherComment, err := workitems.CreateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, other.ID, input, key)
	must(t, err)
	if otherComment.ID == comment.ID || otherComment.RecordID != other.ID {
		t.Fatalf("the same key in a different work item did not create a distinct comment: %+v", otherComment)
	}
	second := newComment(peer, item.ID, "同一个幂等键由另一个成员使用", key)
	if second.ID == comment.ID || second.AuthorMemberID != peer.MemberID {
		t.Fatalf("the original member's key was reused by another member: %+v", second)
	}
	firstPage := list(viewer, item.ID, workitemfixture.RecordPageQuery{Limit: 1})
	assertItems(firstPage, second)
	if firstPage.NextCursor == "" {
		t.Fatalf("expected a comment cursor: %+v", firstPage)
	}
	lastPage := list(viewer, item.ID, workitemfixture.RecordPageQuery{Limit: 1, Cursor: firstPage.NextCursor})
	assertItems(lastPage, comment)
	if lastPage.NextCursor != "" {
		t.Fatalf("finished list returned a continuation: %+v", lastPage)
	}
	_, err = workitems.RecordComments(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, workitemfixture.RecordPageQuery{Cursor: firstPage.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = workitems.RecordComments(ctx, workItemActorForAPITest(t, viewer), project.ID, other.ID, workitemfixture.RecordPageQuery{Cursor: firstPage.NextCursor})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
	_, err = workitems.RecordComment(ctx, workItemActorForAPITest(t, viewer), project.ID, other.ID, comment.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_comment_not_found")

	change := workitemfixture.UpdateRecordCommentInput{Body: changedBody, Revision: comment.Revision}
	for _, denied := range []testworld.Actor{peer, admin} {
		_, err = workitems.UpdateRecordComment(ctx, workItemActorForAPITest(t, denied), project.ID, item.ID, comment.ID, change)
		requireDomainError(t, err, http.StatusForbidden, "record_comment_forbidden")
	}
	requireDomainError(t, workitems.DeleteRecordComment(ctx, workItemActorForAPITest(t, peer), project.ID, item.ID, comment.ID, comment.Revision), http.StatusForbidden, "record_comment_forbidden")
	_, err = workitems.UpdateRecordComment(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, comment.ID, change)
	requireDomainError(t, err, http.StatusForbidden, "project_read_only")
	changed, err := workitems.UpdateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, comment.ID, change)
	must(t, err)
	if changed.ID != comment.ID || changed.Revision != comment.Revision+1 || changed.Body != changedBody ||
		changed.AuthorMemberID != author.MemberID || !changed.CreatedAt.Equal(comment.CreatedAt) || changed.UpdatedAt.Before(comment.UpdatedAt) {
		t.Fatalf("comment edit changed identity or omitted revision: %+v", changed)
	}
	_, err = workitems.UpdateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, comment.ID, change)
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	requireDomainError(t, workitems.DeleteRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, comment.ID, comment.Revision), http.StatusConflict, "stale_revision")
	beforeNoOp := actionPolicyCounts(t, db, admin.TenantID, project.ID)
	noOp, err := workitems.UpdateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, comment.ID, workitemfixture.UpdateRecordCommentInput{
		Body: "  " + changedBody + "  ", Revision: changed.Revision,
	})
	must(t, err)
	if noOp.Revision != changed.Revision || !noOp.UpdatedAt.Equal(changed.UpdatedAt) || actionPolicyCounts(t, db, admin.TenantID, project.ID) != beforeNoOp {
		t.Fatalf("an identical normalized comment edit changed revision or wrote an event: %+v", noOp)
	}
	current := newComment(author, item.ID, initialBody, key)
	if current.ID != changed.ID || current.Body != changed.Body || current.Revision != changed.Revision {
		t.Fatalf("matching create retry did not return the current visible comment: %+v", current)
	}
	assertRecordRevision(item)

	assertRollback := func(event string, write func() error) {
		t.Helper()
		const guard = "test_fail_comment_outbox"
		before := actionPolicyCounts(t, db, admin.TenantID, project.ID)
		_, err := db.ExecContext(ctx, `ALTER TABLE event_outbox ADD CONSTRAINT `+guard+` CHECK (event_type <> '`+event+`') NOT VALID`)
		must(t, err)
		failure := write()
		_, err = db.ExecContext(ctx, `ALTER TABLE event_outbox DROP CONSTRAINT `+guard)
		must(t, err)
		if failure == nil || !strings.Contains(failure.Error(), guard) || actionPolicyCounts(t, db, admin.TenantID, project.ID) != before {
			t.Fatalf("forced outbox failure did not roll back %s: %v", event, failure)
		}
		assertItems(list(viewer, item.ID, workitemfixture.RecordPageQuery{}), second, changed)
		assertRecordRevision(item)
	}
	faultInput := workitemfixture.CreateRecordCommentInput{Body: "一次失败后仍可重新创建"}
	assertRollback("work_item.comment_created", func() error {
		_, err := workitems.CreateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, faultInput, "comment-fault-retry")
		return err
	})
	assertRollback("work_item.comment_updated", func() error {
		_, err := workitems.UpdateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, changed.ID, workitemfixture.UpdateRecordCommentInput{Body: initialBody, Revision: changed.Revision})
		return err
	})
	assertRollback("work_item.comment_deleted", func() error {
		return workitems.DeleteRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, changed.ID, changed.Revision)
	})
	retried := newComment(author, item.ID, faultInput.Body, "comment-fault-retry")
	must(t, workitems.DeleteRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, retried.ID, retried.Revision))
	must(t, workitems.DeleteRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, second.ID, second.Revision))
	assertItems(list(viewer, item.ID, workitemfixture.RecordPageQuery{}), changed)
	assertRecordRevision(item)

	_, err = world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, lifecycleFixtureRevision(t, world, admin, project.ID, item.ID), true)
	must(t, err)
	assertItems(list(viewer, item.ID, workitemfixture.RecordPageQuery{}), changed)
	if read := getComment(viewer, item.ID, changed.ID); read.Body != changed.Body {
		t.Fatalf("archive obscured an authorized comment: %+v", read)
	}
	_, err = workitems.CreateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, input, key)
	requireDomainError(t, err, http.StatusConflict, "record_archived")
	_, err = workitems.UpdateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, changed.ID, workitemfixture.UpdateRecordCommentInput{Body: initialBody, Revision: changed.Revision})
	requireDomainError(t, err, http.StatusConflict, "record_archived")
	requireDomainError(t, workitems.DeleteRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, changed.ID, changed.Revision), http.StatusConflict, "record_archived")
	must(t, world.WorkItems.DeleteRecord(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, lifecycleFixtureRevision(t, world, admin, project.ID, item.ID)))
	_, err = workitems.RecordComments(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, workitemfixture.RecordPageQuery{})
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = workitems.RecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, changed.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = workitems.CreateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, input, key)
	requireDomainError(t, err, http.StatusNotFound, "record_not_found")
	_, err = world.WorkItems.RestoreRecordFromRecycleBin(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, recycleFixtureRevision(t, world, admin, project.ID, item.ID))
	must(t, err)
	assertItems(list(viewer, item.ID, workitemfixture.RecordPageQuery{}), changed)
	active, err := world.WorkItems.SetRecordArchived(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, lifecycleFixtureRevision(t, world, admin, project.ID, item.ID), false)
	must(t, err)
	must(t, world.Definition.RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, author.MemberID))
	_, err = workitems.RecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, changed.ID)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	_, err = workitems.CreateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, input, key)
	requireDomainError(t, err, http.StatusNotFound, "project_not_found")
	assertItems(list(viewer, item.ID, workitemfixture.RecordPageQuery{}), changed)
	_, err = world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, author.MemberID, "editor")
	must(t, err)
	must(t, workitems.DeleteRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, changed.ID, changed.Revision))
	assertItems(list(viewer, item.ID, workitemfixture.RecordPageQuery{}))
	_, err = workitems.RecordComment(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, changed.ID)
	requireDomainError(t, err, http.StatusNotFound, "record_comment_not_found")
	_, err = workitems.CreateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, input, key)
	requireDomainError(t, err, http.StatusNotFound, "record_comment_not_found")
	_, err = workitems.CreateRecordComment(ctx, workItemActorForAPITest(t, author), project.ID, item.ID, workitemfixture.CreateRecordCommentInput{Body: changedBody}, key)
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	assertRecordRevision(active)

	var types string
	var privateMetadata int
	must(t, db.QueryRowContext(ctx, `SELECT COALESCE(string_agg(a.event_type, ',' ORDER BY o.position),''),
		count(*) FILTER (WHERE a.resource_type='record_comment' AND a.actor_member_id=$4 AND NOT o.customer_visible
		AND o.customer_payload IS NULL AND o.payload->'data'=a.details AND a.private_changes IS NULL
		AND o.payload #>> '{resource,revision}'=a.resource_revision::text
		AND a.details=jsonb_build_object('recordId',$5::text,'commentId',$3::text)
		AND position('comment-initial-private-body' in o.payload::text)=0
		AND position('edited-comment-private-body' in o.payload::text)=0)
		FROM audit_events a JOIN event_outbox o ON (o.tenant_id,o.project_id,o.event_id)=(a.tenant_id,a.project_id,a.id)
		WHERE (a.tenant_id,a.project_id,a.resource_id)=($1,$2,$3)`, admin.TenantID, project.ID, changed.ID, author.MemberID, item.ID).
		Scan(&types, &privateMetadata))
	if types != strings.Join([]string{"work_item.comment_created", "work_item.comment_updated", "work_item.comment_deleted"}, ",") || privateMetadata != 3 {
		t.Fatalf("comment operations lost an event or exposed private content: %s (%d)", types, privateMetadata)
	}
	history, err := world.WorkItems.RecordHistory(ctx, workItemActorForAPITest(t, viewer), project.ID, item.ID, workitemmodel.RecordPageQuery{})
	must(t, err)
	wantRevisions := map[string]int64{"work_item.comment_created": 1, "work_item.comment_updated": 2, "work_item.comment_deleted": 3}
	for _, entry := range history.Items {
		if !strings.HasPrefix(entry.Type, "work_item.comment_") {
			continue
		}
		var data map[string]json.RawMessage
		must(t, json.Unmarshal(entry.Data, &data))
		if string(data["commentId"]) != `"`+changed.ID+`"` {
			continue
		}
		var commentRevision int64
		must(t, json.Unmarshal(data["commentRevision"], &commentRevision))
		wire, err := json.Marshal(entry)
		must(t, err)
		var projected map[string]json.RawMessage
		must(t, json.Unmarshal(wire, &projected))
		if len(data) != 3 || string(data["recordId"]) != `"`+item.ID+`"` || wantRevisions[entry.Type] != commentRevision ||
			len(entry.Changes) != 0 || projected["revision"] != nil {
			t.Fatalf("comment history leaked a body or used the work item revision: %s", wire)
		}
		delete(wantRevisions, entry.Type)
	}
	if len(wantRevisions) != 0 {
		t.Fatalf("comment history omitted lifecycle entries: %v", wantRevisions)
	}
}
