package server_test

import (
	"cmp"
	"context"
	"database/sql"
	"slices"
	"testing"
	"time"

	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	notificationdata "github.com/AsterLabsHQ/aster-server/internal/data/notification"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/workitemfixture"
)

func TestMemberNotificationWritersAndReadMarksShareRecipientLocksOnPostgres(t *testing.T) {
	db := openViewIntegrationDB(t, t.Context())
	repo := projectfixture.New(db)
	notifications := repo.Notifications

	t.Run("two producers merge under shared project locks", func(t *testing.T) {
		f := newNotificationLockFixture(t, db, repo, notifications, "chen")
		first, firstPID := f.beginWriter(t)
		must(t, f.write(first, 0, "chen"))
		second, secondPID := f.beginWriter(t)
		finished := f.writeAndCommit(second, 1, "chen")
		awaitNotificationLock(t, f.ctx, db, firstPID, secondPID, "advisory")
		must(t, first.Commit())
		must(t, <-finished)
		f.requireMerged(t, "chen")
	})

	t.Run("mark one first opens a new unread head", func(t *testing.T) {
		f := newNotificationLockFixture(t, db, repo, notifications, "chen")
		f.publish(t, 0, "chen")
		before := f.page(t, "chen", false).Items[0]

		headerLock, err := db.BeginTx(f.ctx, nil)
		must(t, err)
		defer headerLock.Rollback()
		var headerLockPID int
		must(t, headerLock.QueryRowContext(f.ctx, `SELECT pg_backend_pid() FROM member_notifications
			WHERE (tenant_id,id)=($1,$2) FOR UPDATE`, f.admin.TenantID, before.ID).Scan(&headerLockPID))

		marked := make(chan markedNotificationResult, 1)
		go func() {
			item, err := notifications.MarkMemberNotificationRead(f.ctx, notificationSubject(f.actor("chen")), before.ID, before.MergeCount)
			marked <- markedNotificationResult{item: item, err: err}
		}()
		markPID := awaitNotificationLock(t, f.ctx, db, headerLockPID, 0, "")
		producer, producerPID := f.beginWriter(t)
		finished := f.writeAndCommit(producer, 1, "chen")
		awaitNotificationLock(t, f.ctx, db, markPID, producerPID, "advisory")
		must(t, headerLock.Commit())
		result := <-marked
		must(t, result.err)
		must(t, <-finished)

		all, unread := f.page(t, "chen", false), f.page(t, "chen", true)
		if result.item.ID != before.ID || result.item.ReadAt == nil || result.item.MergeCount != 1 ||
			len(all.Items) != 2 || all.UnreadCount != 1 || unread.UnreadCount != 1 || len(unread.Items) != 1 ||
			unread.Items[0].ID == before.ID || unread.Items[0].MergeCount != 1 ||
			!unread.Items[0].LatestAt.Equal(f.sources[1].at) {
			t.Fatalf("mark-first did not leave a new unread head: marked=%+v all=%+v unread=%+v", result.item, all, unread)
		}
	})

	t.Run("equal-time merge survives stale acknowledgements across projects", func(t *testing.T) {
		f := newNotificationLockFixture(t, db, repo, notifications, "zhou")
		other := newNotificationLockFixture(t, db, repo, notifications, "zhou")
		f.sources[1].at = f.sources[0].at
		f.publish(t, 0, "zhou")
		other.publish(t, 0, "zhou")
		before := f.page(t, "zhou", true).Items[0]
		otherBefore := other.page(t, "zhou", true).Items[0]
		producer, producerPID := f.beginWriter(t)
		must(t, f.write(producer, 1, "zhou"))

		marked := make(chan markedNotificationResult, 1)
		go func() {
			count, err := notifications.MarkMemberNotificationsRead(f.ctx, notificationSubject(f.actor("zhou")), "",
				notificationReadSnapshots(before, otherBefore))
			marked <- markedNotificationResult{count: count, err: err}
		}()
		awaitNotificationLock(t, f.ctx, db, producerPID, 0, "advisory")
		must(t, producer.Commit())
		result := <-marked
		must(t, result.err)
		page, err := notifications.MemberNotifications(f.ctx, notificationSubject(f.actor("zhou")), notificationfixture.MemberNotificationQuery{UnreadOnly: true})
		must(t, err)
		count, err := notifications.CountUnreadMemberNotifications(f.ctx, notificationSubject(f.actor("zhou")), "", "")
		must(t, err)
		all := f.page(t, "zhou", false)
		if result.count != 1 || count != 1 || page.UnreadCount != 1 || len(page.Items) != 1 ||
			len(all.Items) != 1 || all.Items[0].ID != before.ID || all.Items[0].ReadAt != nil ||
			all.Items[0].MergeCount != before.MergeCount+1 || !all.Items[0].LatestAt.Equal(before.LatestAt) {
			t.Fatalf("bulk mark swallowed an unseen same-time merge: marked=%d count=%d unread=%+v source=%+v", result.count, count, page, all)
		}
		stale, err := notifications.MarkMemberNotificationRead(f.ctx, notificationSubject(f.actor("zhou")), before.ID, before.MergeCount)
		must(t, err)
		if stale.ReadAt != nil || stale.MergeCount != before.MergeCount+1 {
			t.Fatalf("stale single acknowledgment swallowed an unseen merge: %+v", stale)
		}
		fresh, err := notifications.MarkMemberNotificationRead(f.ctx, notificationSubject(f.actor("zhou")), stale.ID, stale.MergeCount)
		must(t, err)
		if fresh.ReadAt == nil {
			t.Fatalf("fresh acknowledgement failed to settle the visible version: %+v", fresh)
		}
	})

	t.Run("reverse recipients acquire the same physical order", func(t *testing.T) {
		f := newNotificationLockFixture(t, db, repo, notifications, "chen", "lin")
		ordered := f.recipientsInLockOrder(t, []string{"chen", "lin"})
		barrier, barrierPID := f.beginWriter(t)
		must(t, notificationfixture.LockMemberNotificationRecipientsTx(f.ctx, barrier, f.admin.TenantID, []string{f.projectID}, ordered[1:]))

		first, firstPID := f.beginWriter(t)
		reversed := slices.Clone(ordered)
		slices.Reverse(reversed)
		firstDone := f.writeAndCommit(first, 0, reversed...)
		awaitNotificationLock(t, f.ctx, db, barrierPID, firstPID, "advisory")

		second, secondPID := f.beginWriter(t)
		secondDone := f.writeAndCommit(second, 1, ordered...)
		// The reversed writer already holds the earlier key while queued on
		// the later one, so the second writer must wait on the first, not the barrier.
		awaitNotificationLock(t, f.ctx, db, firstPID, secondPID, "advisory")
		must(t, barrier.Commit())
		must(t, <-firstDone)
		must(t, <-secondDone)
		for _, member := range ordered {
			f.requireMerged(t, member)
		}
	})
}

type markedNotificationResult struct {
	item  notificationfixture.MemberNotification
	count int64
	err   error
}

func notificationReadSnapshots(items ...notificationfixture.MemberNotification) []notificationfixture.MemberNotificationReadSnapshot {
	snapshots := make([]notificationfixture.MemberNotificationReadSnapshot, len(items))
	for i, item := range items {
		snapshots[i] = notificationfixture.MemberNotificationReadSnapshot{ID: item.ID, MergeCount: item.MergeCount}
	}
	return snapshots
}

type notificationLockFixture struct {
	ctx                 context.Context
	db                  *sql.DB
	notifications       *notificationdata.Service
	admin               testworld.Actor
	projectID, recordID string
	sources             [2]struct {
		commentID, eventID string
		at                 time.Time
	}
}

func newNotificationLockFixture(t *testing.T, db *sql.DB, repo *projectfixture.World, notifications *notificationdata.Service, recipients ...string) notificationLockFixture {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	t.Cleanup(cancel)
	f := notificationLockFixture{ctx: ctx, db: db, notifications: notifications, admin: testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}}
	project := notificationMergeProject(t, repo, f.admin, "通知锁序测试", projectfixture.BatchWorkflowMigrationDefinition())
	f.projectID = project.ID
	for _, member := range recipients {
		_, err := repo.Definition.SetProjectMember(ctx, definitionActorForAPITest(t, f.admin), f.projectID, member, "viewer")
		must(t, err)
	}
	item, err := createAPITestRecord(t, repo.WorkItems, ctx, f.admin, f.projectID, workitemmodel.CreateWorkItemInput{TypeID: "issue", Title: "并发通知锁范围"}, "")
	must(t, err)
	f.recordID = item.ID
	// Seed real audit/outbox events before invoking the follower writer on
	// independently controlled transactions. No public business command owns an exclusive project lock here.
	for i, body := range []string{"来源一", "来源二"} {
		comment, err := repo.WorkItems.CreateRecordComment(ctx, workItemActorForAPITest(t, f.admin), f.projectID, f.recordID, workitemfixture.CreateRecordCommentInput{Body: body}, "")
		must(t, err)
		f.sources[i].commentID = comment.ID
		must(t, db.QueryRowContext(ctx, `SELECT event_id, occurred_at FROM event_outbox
			WHERE (tenant_id,project_id,event_type)=($1,$2,'work_item.comment_created')
			AND payload->'resource'->>'id'=$3`, f.admin.TenantID, f.projectID, comment.ID).
			Scan(&f.sources[i].eventID, &f.sources[i].at))
	}
	return f
}

func (f notificationLockFixture) actor(member string) testworld.Actor {
	return testworld.Actor{TenantID: f.admin.TenantID, MemberID: member}
}

func (f notificationLockFixture) beginWriter(t *testing.T) (*sql.Tx, int) {
	t.Helper()
	tx, err := f.db.BeginTx(f.ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	must(t, err)
	t.Cleanup(func() { _ = tx.Rollback() })
	var pid int
	must(t, tx.QueryRowContext(f.ctx, `SELECT pg_backend_pid() FROM projects
		WHERE (tenant_id,id)=($1,$2) FOR SHARE`, f.admin.TenantID, f.projectID).Scan(&pid))
	return tx, pid
}

func (f notificationLockFixture) write(tx *sql.Tx, i int, members ...string) error {
	source := f.sources[i]
	return notificationdata.WriteFollowerNotificationsTx(f.ctx, tx, notificationtx.FollowerWrite{
		Event: notificationmodel.NotificationEvent{
			TenantID: f.admin.TenantID, ProjectID: f.projectID, ID: source.eventID,
			Type: "work_item.comment_created", OccurredAt: source.at,
		},
		RecordID: f.recordID, CommentID: source.commentID,
	}, members)
}

func (f notificationLockFixture) publish(t *testing.T, i int, members ...string) {
	t.Helper()
	tx, _ := f.beginWriter(t)
	must(t, f.write(tx, i, members...))
	must(t, tx.Commit())
}

func (f notificationLockFixture) writeAndCommit(tx *sql.Tx, i int, members ...string) <-chan error {
	result := make(chan error, 1)
	go func() {
		err := f.write(tx, i, members...)
		if err == nil {
			err = tx.Commit()
		}
		result <- err
	}()
	return result
}

func (f notificationLockFixture) page(t *testing.T, member string, unread bool) notificationfixture.MemberNotificationPage {
	t.Helper()
	page, err := f.notifications.MemberNotifications(f.ctx, notificationSubject(f.actor(member)), notificationfixture.MemberNotificationQuery{ProjectID: f.projectID, UnreadOnly: unread})
	must(t, err)
	return page
}

func (f notificationLockFixture) requireMerged(t *testing.T, member string) {
	t.Helper()
	var receipts, headers, mergeCount int
	var latestEvent string
	var latestAt time.Time
	must(t, f.db.QueryRowContext(f.ctx, `SELECT count(*), count(DISTINCT h.id), max(h.merge_count),
		max(h.latest_source_id), max(h.latest_at)
		FROM member_notifications h JOIN member_follower_notifications receipt
			ON (h.tenant_id,h.id)=(receipt.tenant_id,receipt.notification_id)
		WHERE (receipt.tenant_id,receipt.project_id,receipt.record_id,receipt.recipient_member_id)=($1,$2,$3,$4)`,
		f.admin.TenantID, f.projectID, f.recordID, member).Scan(&receipts, &headers, &mergeCount, &latestEvent, &latestAt))
	page := f.page(t, member, true)
	if receipts != 2 || headers != 1 || mergeCount != 2 || latestEvent != f.sources[1].eventID ||
		!latestAt.Equal(f.sources[1].at) || len(page.Items) != 1 || page.UnreadCount != 1 {
		t.Fatalf("member %s: receipts=%d headers=%d merge=%d latest=%s at %v unread=%+v",
			member, receipts, headers, mergeCount, latestEvent, latestAt, page)
	}
}

func (f notificationLockFixture) recipientsInLockOrder(t *testing.T, members []string) []string {
	t.Helper()
	type keyedRecipient struct {
		member string
		key    int64
	}
	keys := make([]keyedRecipient, 0, len(members))
	for _, member := range members {
		tx, pid := f.beginWriter(t)
		must(t, notificationfixture.LockMemberNotificationRecipientsTx(f.ctx, tx, f.admin.TenantID, []string{f.projectID}, []string{member}))
		var key int64
		must(t, tx.QueryRowContext(f.ctx, `SELECT (classid::bigint << 32) | (objid::bigint # 2147483648) FROM pg_locks
			WHERE pid=$1 AND locktype='advisory' AND granted`, pid).Scan(&key))
		must(t, tx.Rollback())
		keys = append(keys, keyedRecipient{member: member, key: key})
	}
	slices.SortFunc(keys, func(a, b keyedRecipient) int { return cmp.Compare(a.key, b.key) })
	if keys[0].key == keys[1].key {
		t.Fatal("fixture recipients share a physical advisory key")
	}
	return []string{keys[0].member, keys[1].member}
}

func awaitNotificationLock(t *testing.T, ctx context.Context, db *sql.DB, blocker, waiter int, waitEvent string) int {
	t.Helper()
	timeout, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	wait := time.NewTicker(10 * time.Millisecond)
	defer wait.Stop()
	for {
		var pid int
		err := db.QueryRowContext(timeout, `SELECT COALESCE((SELECT pid FROM pg_stat_activity
			WHERE $1::int=ANY(pg_blocking_pids(pid)) AND ($2::int=0 OR pid=$2)
				AND ($3::text='' OR wait_event=$3) LIMIT 1),0)`, blocker, waiter, waitEvent).Scan(&pid)
		if err != nil {
			t.Fatalf("observe waiter %d behind %d (%s): %v", waiter, blocker, waitEvent, err)
		}
		if pid != 0 {
			return pid
		}
		select {
		case <-timeout.Done():
			t.Fatalf("waiter %d did not queue behind %d (%s)", waiter, blocker, waitEvent)
		case <-wait.C:
		}
	}
}
