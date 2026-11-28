package store_test

import (
	"net/http"
	"testing"

	"ones.local/backend/internal/store"
)

func TestEventSubscriptionCursorHistoryOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := openProjectModelTestDB(t, ctx)
	repo := store.New(db)
	owner := store.Principal{TenantID: store.DemoTenantID, MemberID: store.DemoMemberID}
	must(t, repo.GrantTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	scopes := []string{store.ApplicationScopeEventsRead, store.ApplicationScopeEventsManage}
	app, err := repo.CreateApplication(ctx, owner, store.CreateApplicationInput{Name: "事件游标历史验证", Visibility: "private", Scopes: scopes})
	must(t, err)
	credentials, err := repo.InstallApplication(ctx, owner, store.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	appActor := issueEventTestPrincipal(t, repo, credentials, nil)
	newProject := func(t *testing.T, name string) eventTestInstallation {
		t.Helper()
		project, err := repo.CreateProject(t.Context(), owner, store.CreateProjectInput{Name: name, TemplateID: "software"})
		must(t, err)
		_, err = repo.SetApplicationProjectGrant(t.Context(), owner, credentials.Installation.ID, project.ID, "viewer")
		must(t, err)
		return eventTestInstallation{owner: owner, app: appActor, project: project, credential: credentials}
	}
	createRecord := func(t *testing.T, install eventTestInstallation, title string) store.Record {
		t.Helper()
		record, err := repo.CreateRecord(t.Context(), owner, install.project.ID, store.CreateRecordInput{TypeID: "bug", Title: title}, "")
		must(t, err)
		return record
	}
	newSubscription := func(t *testing.T, install eventTestInstallation) store.EventSubscription {
		t.Helper()
		sub, err := repo.CreateEventSubscription(t.Context(), install.app, store.CreateEventSubscriptionInput{
			InstallationID: install.credential.Installation.ID,
			ProjectID:      install.project.ID,
			EventTypes:     []string{"work_item.created"},
		})
		must(t, err)
		return sub
	}
	type persistedEvent struct {
		position int64
		id       string
		visible  bool
	}
	tail := func(t *testing.T, install eventTestInstallation) persistedEvent {
		t.Helper()
		var event persistedEvent
		must(t, db.QueryRowContext(t.Context(), `SELECT position, event_id, customer_visible FROM event_outbox
			WHERE (tenant_id,project_id)=($1,$2) ORDER BY position DESC LIMIT 1`, owner.TenantID, install.project.ID).
			Scan(&event.position, &event.id, &event.visible))
		return event
	}
	removeTail := func(t *testing.T, install eventTestInstallation, position int64, wantRemoved int64) {
		t.Helper()
		removed, err := db.ExecContext(t.Context(), `DELETE FROM event_outbox WHERE (tenant_id,project_id)=($1,$2) AND position >= $3`,
			owner.TenantID, install.project.ID, position)
		must(t, err)
		count, err := removed.RowsAffected()
		must(t, err)
		if count != wantRemoved {
			t.Fatalf("deleted %d isolated outbox rows, want %d", count, wantRemoved)
		}
	}
	resetPosition := func(t *testing.T, position int64) {
		t.Helper()
		// The fixture owns an isolated schema and runs its writers serially.
		_, err := db.ExecContext(t.Context(), `SELECT setval(pg_get_serial_sequence('event_outbox','position'), $1, false)`, position)
		must(t, err)
	}
	pull := func(t *testing.T, install eventTestInstallation, sub store.EventSubscription, cursor string, limit int) store.EventFeedPage {
		t.Helper()
		page, err := repo.EventSubscriptionEvents(t.Context(), install.app, sub.ID, store.EventFeedQuery{Cursor: cursor, Limit: limit})
		must(t, err)
		return page
	}
	requireChanged := func(t *testing.T, install eventTestInstallation, sub store.EventSubscription, cursor string) {
		t.Helper()
		_, err := repo.EventSubscriptionEvents(t.Context(), install.app, sub.ID, store.EventFeedQuery{Cursor: cursor})
		requireDomainError(t, err, http.StatusGone, "event_cursor_history_changed")
	}
	assertOnly := func(t *testing.T, page store.EventFeedPage, install eventTestInstallation, record store.Record) {
		t.Helper()
		if page.HasMore || len(page.Items) != 1 {
			t.Fatalf("expected exactly one scoped work item event, got %+v", page)
		}
		assertSubscriptionWorkItem(t, page.Items[0], install, "work_item.created", record.ID)
	}

	t.Run("restored history has a lower tail or reuses the page position", func(t *testing.T) {
		install := newProject(t, "游标位置重用")
		sub := newSubscription(t, install)
		first := createRecord(t, install, "游标页尾")
		original := tail(t, install)
		second := createRecord(t, install, "游标页之后")
		page := pull(t, install, sub, sub.StartCursor, 1)
		if len(page.Items) != 1 || !page.HasMore || page.Items[0].ID != original.id {
			t.Fatalf("partial page did not end at the expected durable event: %+v", page)
		}
		assertSubscriptionWorkItem(t, page.Items[0], install, "work_item.created", first.ID)
		assertOnly(t, pull(t, install, sub, page.NextCursor, 1), install, second)

		removeTail(t, install, original.position, 2)
		if current := tail(t, install); current.position >= original.position {
			t.Fatalf("fixture outbox tail did not move behind the issued cursor: %+v", current)
		}
		requireChanged(t, install, sub, page.NextCursor)
		resetPosition(t, original.position)
		createRecord(t, install, "恢复后首个新事件")
		if reused := tail(t, install); reused.position != original.position || reused.id == original.id || !reused.visible {
			t.Fatalf("fixture did not put a different visible event at the old position: %+v", reused)
		}
		createRecord(t, install, "可能被旧游标跳过的后续事件")
		requireChanged(t, install, sub, page.NextCursor)

		checkpoint, err := repo.EventSubscriptionCheckpoint(t.Context(), install.app, sub.ID)
		must(t, err)
		fresh := createRecord(t, install, "新检查点之后")
		assertOnly(t, pull(t, install, sub, checkpoint.Cursor, 0), install, fresh)
	})

	t.Run("final page and checkpoint anchor a hidden watermark", func(t *testing.T) {
		install := newProject(t, "游标绑定未订阅事件")
		sub := newSubscription(t, install)
		first := createRecord(t, install, "可读事件之后有项目操作")
		visible := tail(t, install)
		_, err := repo.SetProjectMember(t.Context(), owner, install.project.ID, "chen", "viewer")
		must(t, err)
		filtered := tail(t, install)
		if filtered.position <= visible.position || filtered.visible {
			t.Fatalf("fixture needs an internal outbox event after the visible event: %+v", filtered)
		}
		page := pull(t, install, sub, sub.StartCursor, 0)
		assertOnly(t, page, install, first)
		checkpoint, err := repo.EventSubscriptionCheckpoint(t.Context(), install.app, sub.ID)
		must(t, err)

		fresh := createRecord(t, install, "内部事件之后")
		assertOnly(t, pull(t, install, sub, page.NextCursor, 0), install, fresh)
		assertOnly(t, pull(t, install, sub, checkpoint.Cursor, 0), install, fresh)
		_, err = db.ExecContext(t.Context(), `DELETE FROM event_outbox WHERE (tenant_id,project_id,position,event_id)=($1,$2,$3,$4)`,
			owner.TenantID, install.project.ID, filtered.position, filtered.id)
		must(t, err)
		// Even with both visible events retained, their cursors cross the disappeared hidden event.
		requireChanged(t, install, sub, page.NextCursor)
		requireChanged(t, install, sub, checkpoint.Cursor)
	})

	t.Run("omitted cursor validates the persisted enrollment history", func(t *testing.T) {
		install := newProject(t, "游标订阅起点历史")
		_, err := repo.SetProjectMember(t.Context(), owner, install.project.ID, "chen", "viewer")
		must(t, err)
		start := tail(t, install)
		sub := newSubscription(t, install)
		if empty := pull(t, install, sub, "", 0); len(empty.Items) != 0 || empty.HasMore {
			t.Fatalf("new enrollment replayed older events: %+v", empty)
		}

		removeTail(t, install, start.position, 1)
		requireChanged(t, install, sub, "")
		requireChanged(t, install, sub, sub.StartCursor)
		_, err = repo.EventSubscriptionCheckpoint(t.Context(), install.app, sub.ID)
		requireDomainError(t, err, http.StatusGone, "event_cursor_history_changed")

		resetPosition(t, start.position)
		createRecord(t, install, "旧入订序号的新事件")
		if reused := tail(t, install); reused.position != start.position || reused.id == start.id {
			t.Fatalf("fixture did not replace the enrolled history: %+v", reused)
		}
		requireChanged(t, install, sub, "")
		requireChanged(t, install, sub, sub.StartCursor)

		// An explicit checkpoint can rebase onto the new event at the same position.
		checkpoint, err := repo.EventSubscriptionCheckpoint(t.Context(), install.app, sub.ID)
		must(t, err)
		fresh := createRecord(t, install, "从新历史恢复")
		assertOnly(t, pull(t, install, sub, checkpoint.Cursor, 0), install, fresh)
		requireChanged(t, install, sub, "")
	})

	t.Run("migration backfills scoped enrollment anchors", func(t *testing.T) {
		intact := newProject(t, "原订阅仍有项目事件")
		intactStart := tail(t, intact)
		intactSub := newSubscription(t, intact)
		missing := newProject(t, "原订阅项目事件缺失")
		missingStart := tail(t, missing)
		missingSub := newSubscription(t, missing)
		removeTail(t, missing, missingStart.position, 1)
		resetPosition(t, missingStart.position)
		foreignAtPosition := createRecord(t, intact, "相同位置的新项目事件")
		if reused := tail(t, intact); reused.position != missingStart.position || reused.id == missingStart.id {
			t.Fatalf("fixture did not replace the lost anchor with another project's event: %+v", reused)
		}
		createRecord(t, missing, "未丢失的较新项目事件")

		_, err := db.ExecContext(t.Context(), `ALTER TABLE event_subscriptions DROP COLUMN start_event_id;
			DELETE FROM schema_migrations WHERE name = '172_event_subscription_start_anchor.sql';`)
		must(t, err)
		must(t, store.Migrate(t.Context(), db))
		for _, check := range []struct {
			install eventTestInstallation
			sub     store.EventSubscription
			start   persistedEvent
			wantID  string
		}{{intact, intactSub, intactStart, intactStart.id}, {missing, missingSub, missingStart, ""}} {
			var position int64
			var id string
			must(t, db.QueryRowContext(t.Context(), `SELECT start_position, COALESCE(start_event_id, '')
				FROM event_subscriptions WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
				owner.TenantID, check.install.project.ID, check.sub.ID).Scan(&position, &id))
			if position != check.start.position || id != check.wantID {
				t.Fatalf("migration stored the wrong scoped enrollment anchor: position=%d id=%q", position, id)
			}
			listed, err := repo.EventSubscriptions(t.Context(), check.install.app, check.install.project.ID)
			must(t, err)
			if len(listed) != 1 || listed[0].ID != check.sub.ID || (listed[0].StartCursor != "") != (check.wantID != "") {
				t.Fatalf("subscription list misrepresents the backfilled enrollment: %+v", listed)
			}
		}
		assertOnly(t, pull(t, intact, intactSub, "", 0), intact, foreignAtPosition)
		requireChanged(t, missing, missingSub, "")
		checkpoint, err := repo.EventSubscriptionCheckpoint(t.Context(), missing.app, missingSub.ID)
		must(t, err)
		fresh := createRecord(t, missing, "新检查点后仍可继续订阅")
		assertOnly(t, pull(t, missing, missingSub, checkpoint.Cursor, 0), missing, fresh)
	})
}
