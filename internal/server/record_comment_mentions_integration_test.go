package server_test

import (
	"net/http"
	"slices"
	"strconv"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestRecordCommentMentionEditsAndIdempotencyOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	notifications := world.Notifications
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	first := testworld.Actor{TenantID: admin.TenantID, MemberID: "chen"}
	second := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	later := testworld.Actor{TenantID: admin.TenantID, MemberID: "zhou"}
	follower := testworld.Actor{TenantID: admin.TenantID, MemberID: "fang"}
	space, err := world.Definition.CreateSpace(ctx, definitionActorForAPITest(t, admin), "评论提及历史")
	must(t, err)
	release := publishAPITestTemplate(t, world, admin, space.ID, configmodel.ProjectDefinition{
		Revision: 1, Types: []configmodel.ProjectWorkItemType{
			{ID: "delivery", Key: "delivery", Name: "交付事项"},
			{ID: "private", Key: "private", Name: "仅参与者可见", Visibility: "participants"},
		},
	})
	project, err := createAPITestProjectFromTemplate(t, ctx, world, admin, configmodel.CreateProjectInput{Name: "评论提及", SpaceID: space.ID}, release)
	must(t, err)
	for _, member := range []testworld.Actor{first, second, later, follower} {
		_, err := world.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.MemberID, "viewer")
		must(t, err)
	}
	makeItem := func(kind, title string) workitemmodel.Record {
		t.Helper()
		item, err := createAPITestRecord(t, world.WorkItems, ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{TypeID: kind, Title: title}, "")
		must(t, err)
		return item
	}
	item := makeItem("delivery", "交付讨论")
	hidden := makeItem("private", "不可读工作项")
	must(t, world.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, first), project.ID, item.ID, "", true))
	must(t, world.WorkItems.SetRecordFollower(ctx, workItemActorForAPITest(t, follower), project.ID, item.ID, "", true))

	const body, key = "请检查交付事项", "comment-with-mentions"
	create := func(recordID string, ids []string) (workitemfixture.RecordComment, error) {
		t.Helper()
		return world.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, recordID, workitemfixture.CreateRecordCommentInput{Body: body, MentionMemberIDs: ids}, key)
	}
	tooMany := make([]string, workitemfixture.MaxRecordCommentMentions+1)
	for i := range tooMany {
		tooMany[i] = "member-" + strconv.Itoa(i)
	}
	for _, invalid := range [][]string{
		{first.MemberID, admin.MemberID},
		{first.MemberID, first.MemberID},
		{first.MemberID, "invalid id"},
		{first.MemberID, "not-project-member"},
		tooMany,
	} {
		_, err := create(item.ID, invalid)
		requireDomainError(t, err, http.StatusBadRequest, "invalid_record_comment_mentions")
	}
	_, err = create(hidden.ID, []string{first.MemberID})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_comment_mentions")
	must(t, world.BootstrapTenantAdmin(ctx, admin.TenantID, admin.MemberID))
	_, err = world.Identity.SetTenantMemberActive(ctx, identityTestSubject(t, admin), admin.RequestID, later.MemberID, false)
	must(t, err)
	_, err = create(item.ID, []string{first.MemberID, later.MemberID})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_comment_mentions")
	_, err = world.Identity.SetTenantMemberActive(ctx, identityTestSubject(t, admin), admin.RequestID, later.MemberID, true)
	must(t, err)
	empty, err := world.WorkItems.RecordComments(ctx, workItemActorForAPITest(t, first), project.ID, item.ID, workitemfixture.RecordPageQuery{})
	must(t, err)
	if len(empty.Items) != 0 {
		t.Fatalf("invalid mention targets created a comment: %+v", empty)
	}

	comment, err := create(item.ID, []string{second.MemberID, first.MemberID})
	must(t, err)
	assertMentions := func(item workitemfixture.RecordComment, revision int64, expected ...string) {
		t.Helper()
		if item.Revision != revision || item.MentionMemberIDs == nil || !slices.Equal(item.MentionMemberIDs, expected) {
			t.Fatalf("unexpected mention selection or revision: %+v, expected=%v revision=%d", item, expected, revision)
		}
	}
	assertMentions(comment, 1, first.MemberID, second.MemberID)
	replayed, err := create(item.ID, []string{first.MemberID, second.MemberID})
	must(t, err)
	if replayed.ID != comment.ID {
		t.Fatalf("reordered mention set did not replay the original comment: %+v", replayed)
	}
	_, err = create(item.ID, []string{first.MemberID})
	requireDomainError(t, err, http.StatusConflict, "idempotency_conflict")
	notice := func(actor testworld.Actor, kind string, count int) {
		t.Helper()
		page, err := notifications.MemberNotifications(ctx, identityTestSubject(t, actor), notificationfixture.MemberNotificationQuery{})
		must(t, err)
		if len(page.Items) != count || page.UnreadCount != int64(count) ||
			slices.ContainsFunc(page.Items, func(n notificationfixture.MemberNotification) bool {
				return n.Kind != kind || n.RecordID != item.ID || n.MergeCount != 1
			}) {
			t.Fatalf("member %s expected %d %s notifications: %+v", actor.MemberID, count, kind, page)
		}
	}
	notice(first, "comment_mention", 1)
	notice(second, "comment_mention", 1)
	notice(follower, "followed_work_item", 1)
	notice(later, "", 0)

	update := func(body string, revision int64, ids []string) workitemfixture.RecordComment {
		t.Helper()
		result, err := world.WorkItems.UpdateRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, comment.ID, workitemfixture.UpdateRecordCommentInput{
			Body: body, Revision: revision, MentionMemberIDs: ids,
		})
		must(t, err)
		return result
	}
	assertMentions(update(body, 1, []string{second.MemberID, first.MemberID}), 1, first.MemberID, second.MemberID)
	const updatedBody = "检查交付事项和描述"
	assertMentions(update(updatedBody, 1, nil), 2, first.MemberID, second.MemberID)
	_, err = world.WorkItems.UpdateRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, comment.ID, workitemfixture.UpdateRecordCommentInput{
		Body: "不应写入", Revision: 2, MentionMemberIDs: []string{first.MemberID, "not-project-member"},
	})
	requireDomainError(t, err, http.StatusBadRequest, "invalid_record_comment_mentions")
	unchanged, err := world.WorkItems.RecordComment(ctx, workItemActorForAPITest(t, first), project.ID, item.ID, comment.ID)
	must(t, err)
	assertMentions(unchanged, 2, first.MemberID, second.MemberID)
	if unchanged.Body != updatedBody {
		t.Fatalf("invalid edit changed the comment body: %+v", unchanged)
	}
	assertMentions(update(updatedBody, 2, []string{later.MemberID, first.MemberID, second.MemberID}),
		3, first.MemberID, second.MemberID, later.MemberID)
	notice(first, "comment_mention", 1)
	notice(second, "comment_mention", 1)
	notice(later, "comment_mention", 1)
	assertMentions(update(updatedBody, 3, []string{}), 4)
	var removedCount int
	must(t, db.QueryRowContext(ctx, `SELECT count(*) FROM record_comment_mentions
		WHERE (tenant_id,project_id,record_id,comment_id)=($1,$2,$3,$4) AND removed_at IS NOT NULL`,
		admin.TenantID, project.ID, item.ID, comment.ID).Scan(&removedCount))
	if removedCount != 3 {
		t.Fatalf("clearing mentions lost history: removed=%d", removedCount)
	}
	assertMentions(update(updatedBody, 4, []string{first.MemberID, later.MemberID}), 5, first.MemberID, later.MemberID)
	assertMentions(update(updatedBody, 5, []string{later.MemberID, first.MemberID}), 5, first.MemberID, later.MemberID)
	replayed, err = create(item.ID, []string{second.MemberID, first.MemberID})
	must(t, err)
	assertMentions(replayed, 5, first.MemberID, later.MemberID)
	notice(first, "comment_mention", 2)
	notice(second, "comment_mention", 1)
	notice(later, "comment_mention", 2)
	notice(follower, "followed_work_item", 1)
	listed, err := world.WorkItems.RecordComments(ctx, workItemActorForAPITest(t, follower), project.ID, item.ID, workitemfixture.RecordPageQuery{})
	must(t, err)
	if len(listed.Items) != 1 {
		t.Fatalf("expected one comment: %+v", listed)
	}
	assertMentions(listed.Items[0], 5, first.MemberID, later.MemberID)
	var firstRevision, laterRevision int64
	must(t, db.QueryRowContext(ctx, `SELECT
		max(first_mentioned_revision) FILTER (WHERE member_id=$5),
		max(first_mentioned_revision) FILTER (WHERE member_id=$6)
		FROM record_comment_mentions WHERE (tenant_id,project_id,record_id,comment_id)=($1,$2,$3,$4) AND removed_at IS NULL`,
		admin.TenantID, project.ID, item.ID, comment.ID, first.MemberID, later.MemberID).Scan(&firstRevision, &laterRevision))
	if firstRevision != 1 || laterRevision != 3 {
		t.Fatalf("mention reactivation rewrote first revisions: first=%d later=%d", firstRevision, laterRevision)
	}
	_, err = world.WorkItems.UpdateRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, comment.ID, workitemfixture.UpdateRecordCommentInput{
		Body: updatedBody, Revision: 4, MentionMemberIDs: []string{},
	})
	requireDomainError(t, err, http.StatusConflict, "stale_revision")
	must(t, world.WorkItems.DeleteRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, item.ID, comment.ID, 5))
	for _, member := range []testworld.Actor{first, second, later} {
		notice(member, "", 0)
	}
	notice(follower, "followed_work_item", 1)
}
