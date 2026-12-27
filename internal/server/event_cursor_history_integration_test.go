package server_test

import (
	"net/http"
	"testing"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/projectfixture"
)

func TestEventSubscriptionCursorHistoryOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	world := projectfixture.New(db)
	owner := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	must(t, world.BootstrapTenantAdmin(ctx, owner.TenantID, owner.MemberID))
	scopes := []string{openplatformbiz.ApplicationScopeEventsRead, openplatformbiz.ApplicationScopeEventsManage}
	app, err := world.OpenPlatform.CreateApplication(ctx, identityTestSubject(t, owner), owner.RequestID, openplatformbiz.CreateApplicationInput{Name: "事件游标历史验证", Visibility: "private", Scopes: scopes})
	must(t, err)
	credentials, err := world.OpenPlatform.InstallApplication(ctx, identityTestSubject(t, owner), owner.RequestID, openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	must(t, err)
	appActor := issueEventTestPrincipal(t, world, credentials, nil)
	newProject := func(t *testing.T, name string) eventTestInstallation {
		t.Helper()
		project, err := createAPITestProjectInOwnSpace(t, world, owner, configmodel.CreateProjectInput{Name: name, TemplateID: "software"})
		must(t, err)
		_, err = world.OpenPlatform.PutApplicationProjectGrant(t.Context(), identityTestSubject(t, owner), owner.RequestID, credentials.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
		must(t, err)
		return eventTestInstallation{owner: owner, app: appActor, project: project, credential: credentials}
	}
	createRecord := func(t *testing.T, install eventTestInstallation, title string) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, world.WorkItems, t.Context(), owner, install.project.ID, workitemmodel.CreateWorkItemInput{TypeID: "bug", Title: title}, "")
		must(t, err)
		return record
	}
	newSubscription := func(t *testing.T, install eventTestInstallation) openplatformbiz.EventSubscription {
		t.Helper()
		sub, err := world.OpenPlatform.CreateEventSubscription(t.Context(), testSubscriptionActor(t, install.app), openplatformbiz.CreateEventSubscriptionInput{
			InstallationID: install.credential.Installation.ID,
			ProjectID:      install.project.ID,
			EventTypes:     []string{"work_item.created"},
		})
		must(t, err)
		return sub
	}
	type persistedEvent struct {
		position int64
		sequence int64
		id       string
		visible  bool
	}
	tail := func(t *testing.T, install eventTestInstallation) persistedEvent {
		t.Helper()
		var event persistedEvent
		must(t, db.QueryRowContext(t.Context(), `SELECT o.position, q.stream_sequence, o.event_id, o.customer_visible
			FROM event_log_positions q JOIN event_outbox o
			ON (o.tenant_id, o.project_id, o.event_id) = (q.tenant_id, q.scope_id, q.event_id)
			WHERE (q.tenant_id,q.scope_kind,q.scope_id)=($1,'project',$2) ORDER BY q.stream_sequence DESC LIMIT 1`,
			owner.TenantID, install.project.ID).Scan(&event.position, &event.sequence, &event.id, &event.visible))
		return event
	}
	removeEvents := func(t *testing.T, install eventTestInstallation, first, last, wantRemoved int64) {
		t.Helper()
		removed, err := db.ExecContext(t.Context(), `WITH removed AS (
			DELETE FROM event_log_positions WHERE (tenant_id,scope_kind,scope_id)=($1,'project',$2)
			AND stream_sequence BETWEEN $3 AND $4 RETURNING event_id
		) DELETE FROM event_outbox o USING removed r WHERE (o.tenant_id,o.project_id,o.event_id)=($1,$2,r.event_id)`,
			owner.TenantID, install.project.ID, first, last)
		must(t, err)
		count, err := removed.RowsAffected()
		must(t, err)
		if count != wantRemoved {
			t.Fatalf("deleted %d isolated outbox rows, want %d", count, wantRemoved)
		}
	}
	resetTail := func(t *testing.T, install eventTestInstallation, event persistedEvent, wantRemoved int64) {
		t.Helper()
		// Rewind both counters inside the isolated fixture before inserting replacement events.
		removeEvents(t, install, event.sequence, tail(t, install).sequence, wantRemoved)
		_, err := db.ExecContext(t.Context(), `UPDATE event_log_streams SET last_sequence = $3 - 1
			WHERE (tenant_id,scope_kind,scope_id)=($1,'project',$2)`, owner.TenantID, install.project.ID, event.sequence)
		must(t, err)
		_, err = db.ExecContext(t.Context(), `SELECT setval(pg_get_serial_sequence('event_outbox','position'), $1, false)`, event.position)
		must(t, err)
	}
	pull := func(t *testing.T, install eventTestInstallation, sub openplatformbiz.EventSubscription, cursor string, limit int) openplatformbiz.EventFeedPage {
		t.Helper()
		page, err := world.OpenPlatform.EventSubscriptionEvents(t.Context(), testSubscriptionActor(t, install.app), sub.ID, openplatformbiz.EventFeedQuery{Cursor: cursor, Limit: limit})
		must(t, err)
		return page
	}
	requireChanged := func(t *testing.T, install eventTestInstallation, sub openplatformbiz.EventSubscription, cursor string) {
		t.Helper()
		_, err := world.OpenPlatform.EventSubscriptionEvents(t.Context(), testSubscriptionActor(t, install.app), sub.ID, openplatformbiz.EventFeedQuery{Cursor: cursor})
		requireDomainError(t, err, http.StatusGone, "event_cursor_history_changed")
	}
	assertOnly := func(t *testing.T, page openplatformbiz.EventFeedPage, install eventTestInstallation, record workitemmodel.Record) {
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
		final := pull(t, install, sub, page.NextCursor, 1)
		assertOnly(t, final, install, second)
		idle := pull(t, install, sub, final.NextCursor, 1)
		if idle.HasMore || len(idle.Items) != 0 {
			t.Fatalf("expected idle poll following the final page: %+v", idle)
		}

		resetTail(t, install, original, 2)
		if current := tail(t, install); current.sequence >= original.sequence {
			t.Fatalf("fixture outbox tail did not move behind the issued cursor: %+v", current)
		}
		requireChanged(t, install, sub, page.NextCursor)
		requireChanged(t, install, sub, final.NextCursor)
		requireChanged(t, install, sub, idle.NextCursor)
		createRecord(t, install, "恢复后首个新事件")
		if reused := tail(t, install); reused.position != original.position || reused.sequence != original.sequence || reused.id == original.id || !reused.visible {
			t.Fatalf("fixture did not put a different visible event at the old position: %+v", reused)
		}
		createRecord(t, install, "可能被旧游标跳过的后续事件")
		requireChanged(t, install, sub, page.NextCursor)

		checkpoint, err := world.OpenPlatform.EventSubscriptionCheckpoint(t.Context(), testSubscriptionActor(t, install.app), sub.ID)
		must(t, err)
		fresh := createRecord(t, install, "新检查点之后")
		assertOnly(t, pull(t, install, sub, checkpoint.Cursor, 0), install, fresh)
	})

	t.Run("hidden tail removal preserves the final page and checkpoint", func(t *testing.T) {
		install := newProject(t, "游标绑定未订阅事件")
		sub := newSubscription(t, install)
		first := createRecord(t, install, "可读事件之后有项目操作")
		visible := tail(t, install)
		_, err := world.Definition.SetProjectMember(t.Context(), definitionActorForAPITest(t, owner), install.project.ID, "chen", "viewer")
		must(t, err)
		filtered := tail(t, install)
		if filtered.sequence <= visible.sequence || filtered.visible {
			t.Fatalf("fixture needs an internal outbox event after the visible event: %+v", filtered)
		}
		page := pull(t, install, sub, sub.StartCursor, 0)
		assertOnly(t, page, install, first)
		checkpoint, err := world.OpenPlatform.EventSubscriptionCheckpoint(t.Context(), testSubscriptionActor(t, install.app), sub.ID)
		must(t, err)

		fresh := createRecord(t, install, "内部事件之后")
		assertOnly(t, pull(t, install, sub, page.NextCursor, 0), install, fresh)
		assertOnly(t, pull(t, install, sub, checkpoint.Cursor, 0), install, fresh)
		removeEvents(t, install, filtered.sequence, filtered.sequence, 1)
		assertOnly(t, pull(t, install, sub, page.NextCursor, 0), install, fresh)
		assertOnly(t, pull(t, install, sub, checkpoint.Cursor, 0), install, fresh)

		removeEvents(t, install, visible.sequence, visible.sequence, 1)
		requireChanged(t, install, sub, page.NextCursor)
		assertOnly(t, pull(t, install, sub, checkpoint.Cursor, 0), install, fresh)
	})

	t.Run("hidden tail replacement is returned from both ordinary continuations", func(t *testing.T) {
		install := newProject(t, "隐藏游标位置重用")
		sub := newSubscription(t, install)
		first := createRecord(t, install, "已送达事件")
		visible := tail(t, install)

		beforeHidden := pull(t, install, sub, sub.StartCursor, 0)
		assertOnly(t, beforeHidden, install, first)
		_, err := world.Definition.SetProjectMember(t.Context(), definitionActorForAPITest(t, owner), install.project.ID, "chen", "viewer")
		must(t, err)
		hidden := tail(t, install)
		if hidden.sequence <= visible.sequence || hidden.visible {
			t.Fatalf("expected a hidden event after the delivered anchor: %+v", hidden)
		}
		afterHidden := pull(t, install, sub, sub.StartCursor, 0)
		assertOnly(t, afterHidden, install, first)
		idle := pull(t, install, sub, afterHidden.NextCursor, 0)
		if idle.HasMore || len(idle.Items) != 0 ||
			len(beforeHidden.NextCursor) != len(afterHidden.NextCursor) ||
			len(beforeHidden.NextCursor) != len(idle.NextCursor) {
			t.Fatalf("a hidden event changed the ordinary pull's visible results or cursor shape: %+v", idle)
		}
		checkpoint, err := world.OpenPlatform.EventSubscriptionCheckpoint(t.Context(), testSubscriptionActor(t, install.app), sub.ID)
		must(t, err)

		resetTail(t, install, hidden, 1)
		replacement := createRecord(t, install, "恢复后重用隐藏位置的可见事件")
		reused := tail(t, install)
		if reused.position != hidden.position || reused.sequence != hidden.sequence || reused.id == hidden.id || !reused.visible {
			t.Fatalf("fixture did not reuse the hidden position with a new visible event: %+v", reused)
		}
		for _, cursor := range []string{beforeHidden.NextCursor, afterHidden.NextCursor, idle.NextCursor} {
			assertOnly(t, pull(t, install, sub, cursor, 1), install, replacement)
		}
		if skipped := pull(t, install, sub, checkpoint.Cursor, 1); skipped.HasMore || len(skipped.Items) != 0 {
			t.Fatalf("explicit checkpoint did not retain its intentionally selected floor: %+v", skipped)
		}
	})

	t.Run("omitted and transferred start cursors retain the enrollment floor", func(t *testing.T) {
		install := newProject(t, "游标订阅起点历史")
		_, err := world.Definition.SetProjectMember(t.Context(), definitionActorForAPITest(t, owner), install.project.ID, "chen", "viewer")
		must(t, err)
		start := tail(t, install)
		sub := newSubscription(t, install)
		if empty := pull(t, install, sub, "", 0); len(empty.Items) != 0 || empty.HasMore {
			t.Fatalf("new enrollment replayed older events: %+v", empty)
		}

		removeEvents(t, install, start.sequence, start.sequence, 1)
		for _, cursor := range []string{"", sub.StartCursor} {
			if page := pull(t, install, sub, cursor, 0); page.HasMore || len(page.Items) != 0 {
				t.Fatalf("enrollment replayed prior events after a hidden tail was removed: %+v", page)
			}
		}
		checkpoint, err := world.OpenPlatform.EventSubscriptionCheckpoint(t.Context(), testSubscriptionActor(t, install.app), sub.ID)
		must(t, err)
		fresh := createRecord(t, install, "隐藏起点消失后的新增工作项")
		for _, cursor := range []string{"", sub.StartCursor, checkpoint.Cursor} {
			assertOnly(t, pull(t, install, sub, cursor, 0), install, fresh)
		}
		memberPage, err := world.OpenPlatform.EventSubscriptionEvents(t.Context(), testSubscriptionActor(t, owner), sub.ID, openplatformbiz.EventFeedQuery{Cursor: sub.StartCursor})
		must(t, err)
		assertOnly(t, memberPage, install, fresh)
		_, err = world.OpenPlatform.EventSubscriptionEvents(t.Context(), testSubscriptionActor(t, install.app), sub.ID, openplatformbiz.EventFeedQuery{Cursor: memberPage.NextCursor})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
		_, err = world.OpenPlatform.EventSubscriptionEvents(t.Context(), testSubscriptionActor(t, owner), sub.ID, openplatformbiz.EventFeedQuery{Cursor: checkpoint.Cursor})
		requireDomainError(t, err, http.StatusBadRequest, "invalid_cursor")
		rotated := issueEventTestPrincipal(t, world, credentials, []string{openplatformbiz.ApplicationScopeEventsRead})
		install.app = rotated
		assertOnly(t, pull(t, install, sub, checkpoint.Cursor, 0), install, fresh)
	})
}
