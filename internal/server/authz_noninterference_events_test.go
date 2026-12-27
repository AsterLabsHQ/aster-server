package server_test

import (
	"database/sql"
	"encoding/json"
	"net/http"
	"net/url"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	projectproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/project"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	openplatformdata "github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	"github.com/AsterLabsHQ/aster-server/internal/data/schema"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
)

const authzEventVisibleType = "visible-item"

const authzEventRestrictedType = "restricted-item"

func TestAuthorizationNotificationNoninterferenceHTTPOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := nativeHTTPTestDB(t, ctx)
	channelConfig, err := notificationfixture.NewChannelConfig(nil, "")
	requireAuthzEventSuccess(t, err)
	notifications := projectproviders.NewNotificationService(platformdb.NewTxManager(db), channelConfig, nil, nil)
	identity := newIdentityTestService(db)
	definitions := newDefinitionTestService(db, identity)
	workItems := newWorkItemTestService(db)
	admin, project := newAuthzEventProject(t, definitions, "Inbox noninterference", "project")
	viewer := testworld.Actor{TenantID: admin.TenantID, MemberID: "lin"}
	_, err = definitions.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, viewer.MemberID, "viewer")
	requireAuthzEventSuccess(t, err)
	credential, err := identity.IssueMemberAccessToken(ctx, identityTestSubject(t, viewer), viewer.MemberID,
		identitybiz.IssueMemberAccessTokenInput{Name: "Inbox noninterference reader"})
	requireAuthzEventSuccess(t, err)
	probe := newAuthzEventHTTPProbe(t, db, identity, newOpenPlatformTestService(db), notifications, admin.TenantID, credential.Token)

	notifyFollower := func(typeID, title string) workitemmodel.Record {
		t.Helper()
		record := createAuthzEventRecord(t, workItems, admin, project.ID, typeID, title)
		requireAuthzEventSuccess(t, workItems.SetRecordFollower(ctx, workItemActorForAPITest(t, viewer), project.ID, record.ID, "", true))
		_, err := workItems.CreateRecordComment(ctx, workItemActorForAPITest(t, admin), project.ID, record.ID,
			workitembiz.CreateRecordCommentInput{Body: "Follower notification fixture"}, "")
		requireAuthzEventSuccess(t, err)
		return record
	}
	older := notifyFollower(authzEventVisibleType, "Older visible notice")
	hidden := notifyFollower(authzEventRestrictedType, "Unavailable notice")
	newer := notifyFollower(authzEventVisibleType, "Newer visible notice")
	fixedTime := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	fixTimes, err := db.ExecContext(ctx, `UPDATE member_notifications notice
		SET created_at=$4::timestamptz + fixture.offset_seconds * interval '1 second',
			latest_at=$4::timestamptz + fixture.offset_seconds * interval '1 second'
		FROM member_follower_notifications follower
		JOIN (VALUES ($5::uuid, 0), ($6::uuid, 1), ($7::uuid, 2)) AS fixture(record_id,offset_seconds)
		ON follower.record_id=fixture.record_id
		WHERE (follower.tenant_id,follower.project_id,follower.recipient_member_id)=($1,$2,$3)
		AND (notice.tenant_id,notice.id)=(follower.tenant_id,follower.notification_id)`,
		admin.TenantID, project.ID, viewer.MemberID, fixedTime, older.ID, hidden.ID, newer.ID)
	requireAuthzEventSuccess(t, err)
	requireAuthzEventRows(t, fixTimes, 3)
	// A real notification was queued while the reader could see the source.
	// Both worlds share the new definition and the same visible notifications.
	adminActor := definitionActorForAPITest(t, admin)
	draft, err := definitions.ProjectDefinitionDraft(ctx, adminActor, project.ID)
	requireAuthzEventSuccess(t, err)
	for i := range draft.Configuration.Types {
		if draft.Configuration.Types[i].ID == authzEventRestrictedType {
			draft.Configuration.Types[i].Visibility = "participants"
		}
	}
	draft, err = definitions.SaveProjectDefinitionDraft(ctx, adminActor, project.ID, configmodel.SaveProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision, Configuration: draft.Configuration,
	})
	requireAuthzEventSuccess(t, err)
	_, err = definitions.PublishProjectDefinitionDraft(ctx, adminActor, project.ID, configmodel.PublishProjectDefinitionDraftInput{
		Revision: draft.Revision, BaseProjectRevision: draft.BaseProjectRevision,
	})
	requireAuthzEventSuccess(t, err)

	var hiddenNotificationID string
	var hiddenMergeCount int
	err = db.QueryRowContext(ctx, `SELECT follower.notification_id, notice.merge_count
		FROM member_follower_notifications follower
		JOIN member_notifications notice ON (notice.tenant_id,notice.id)=(follower.tenant_id,follower.notification_id)
		WHERE (follower.tenant_id,follower.project_id,follower.recipient_member_id,follower.record_id)=($1,$2,$3,$4)`,
		admin.TenantID, project.ID, viewer.MemberID, hidden.ID).Scan(&hiddenNotificationID, &hiddenMergeCount)
	requireAuthzEventSuccess(t, err)

	listPath := "/open/v1/me/notifications?projectId=" + project.ID + "&kind=followed_work_item&unreadOnly=true&limit=1"
	countPath := "/open/v1/me/notifications/unread-count?projectId=" + project.ID + "&kind=followed_work_item"
	markPath := "/open/v1/me/notifications/" + hiddenNotificationID + ":read"
	observe := func() (pages, unread, mark []testworld.Response) {
		t.Helper()
		pages = captureAuthzWorld(t, "paged personal inbox", testworld.Query{
			Fetch: probe(http.MethodGet, listPath, nil), Pagination: testworld.Pagination{CursorField: "nextCursor"},
		}, http.StatusOK, 2)
		unread = captureAuthzWorld(t, "personal unread count", testworld.Query{
			Fetch: probe(http.MethodGet, countPath, nil),
		}, http.StatusOK, 1)
		mark = captureAuthzWorld(t, "hidden personal read mark", testworld.Query{
			Fetch: probe(http.MethodPost, markPath, map[string]int{"mergeCount": hiddenMergeCount}),
		}, http.StatusNotFound, 1)
		for i, record := range []workitemmodel.Record{newer, older} {
			var page notificationbiz.MemberNotificationPage
			requireAuthzEventSuccess(t, json.Unmarshal(pages[i].Body, &page))
			if page.UnreadCount != 2 || len(page.Items) != 1 || page.Items[0].RecordID != record.ID ||
				page.Items[0].EventType != "work_item.comment_created" || page.Items[0].Content == nil ||
				(page.NextCursor != "") != (i == 0) {
				t.Fatalf("unexpected inbox page %d: %+v", i, page)
			}
		}
		var count struct {
			UnreadCount int `json:"unreadCount"`
		}
		requireAuthzEventSuccess(t, json.Unmarshal(unread[0].Body, &count))
		if count.UnreadCount != 2 {
			t.Fatalf("unexpected unread count %d", count.UnreadCount)
		}
		var refusal struct {
			Code string `json:"code"`
		}
		requireAuthzEventSuccess(t, json.Unmarshal(mark[0].Body, &refusal))
		if refusal.Code != "member_notification_not_found" {
			t.Fatalf("unexpected read-mark refusal %q", refusal.Code)
		}
		return pages, unread, mark
	}
	withHiddenPages, withHiddenUnread, withHiddenMark := observe()
	var readAt sql.NullTime
	err = db.QueryRowContext(ctx, `SELECT read_at FROM member_notifications
		WHERE tenant_id=$1 AND id=$2`, admin.TenantID, hiddenNotificationID).Scan(&readAt)
	requireAuthzEventSuccess(t, err)
	if readAt.Valid {
		t.Fatal("denied read mark changed the hidden notification")
	}
	tx, err := db.BeginTx(ctx, nil)
	requireAuthzEventSuccess(t, err)
	defer tx.Rollback()
	result, err := tx.ExecContext(ctx, `DELETE FROM member_follower_notifications
		WHERE tenant_id=$1 AND notification_id=$2`, admin.TenantID, hiddenNotificationID)
	requireAuthzEventSuccess(t, err)
	requireAuthzEventRows(t, result, 1)
	result, err = tx.ExecContext(ctx, `DELETE FROM member_notifications
		WHERE tenant_id=$1 AND id=$2`, admin.TenantID, hiddenNotificationID)
	requireAuthzEventSuccess(t, err)
	requireAuthzEventRows(t, result, 1)
	requireAuthzEventSuccess(t, tx.Commit())
	withoutHiddenPages, withoutHiddenUnread, withoutHiddenMark := observe()
	requireAuthzEventSuccess(t, testworld.Equal(withHiddenPages, withoutHiddenPages))
	requireAuthzEventSuccess(t, testworld.Equal(withHiddenUnread, withoutHiddenUnread))
	requireAuthzEventSuccess(t, testworld.Equal(withHiddenMark, withoutHiddenMark))
}

func TestAuthorizationEventFeedNoninterferenceHTTPOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := nativeHTTPTestDB(t, ctx)
	identity := newIdentityTestService(db)
	admin, project := newAuthzEventProject(t, newDefinitionTestService(db, identity), "Event feed noninterference", "participants")
	requireAuthzEventSuccess(t, identityfixture.BootstrapTenantAdmin(ctx, db, admin.TenantID, admin.MemberID))
	platform := newOpenPlatformTestService(db)
	subject := openPlatformTestSubject(t, admin)
	scopes := []string{openplatformbiz.ApplicationScopeEventsRead, openplatformbiz.ApplicationScopeEventsManage}
	app, err := platform.CreateApplication(ctx, subject, "event-feed-http-test", openplatformbiz.CreateApplicationInput{
		Name: "Event feed reader", Visibility: "private", Scopes: scopes,
	})
	requireAuthzEventSuccess(t, err)
	credential, err := platform.InstallApplication(ctx, subject, "event-feed-http-test", openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	requireAuthzEventSuccess(t, err)
	_, err = platform.PutApplicationProjectGrant(ctx, subject, "event-feed-http-test", credential.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false})
	requireAuthzEventSuccess(t, err)
	token, err := platform.IssueApplicationToken(ctx, credential.Installation.TenantID, credential.ClientID, credential.ClientSecret, nil)
	requireAuthzEventSuccess(t, err)
	probe := newAuthzEventHTTPProbe(t, db, identity, platform, nil, admin.TenantID, token.AccessToken)

	// Remove definition bootstrap events before subscribing so that enrollment starts at the zero anchor.
	_, err = db.ExecContext(ctx, `DELETE FROM event_outbox WHERE tenant_id=$1 AND project_id=$2`, admin.TenantID, project.ID)
	requireAuthzEventSuccess(t, err)

	const createdEvent = "work_item.created"
	sub, err := platform.CreateEventSubscription(ctx, openplatformbiz.EventActor{Subject: subject}, openplatformbiz.CreateEventSubscriptionInput{
		InstallationID: credential.Installation.ID, ProjectID: project.ID, EventTypes: []string{createdEvent},
	})
	requireAuthzEventSuccess(t, err)
	feedPath := "/open/v1/subscriptions/" + sub.ID + "/events?limit=1"
	query := testworld.Query{
		Fetch:         probe(http.MethodGet, feedPath, nil),
		InitialCursor: sub.StartCursor,
		Pagination:    testworld.Pagination{CursorField: "nextCursor", MoreField: "hasMore", Opaque: true},
	}
	observeEmpty := func() []testworld.Response {
		t.Helper()
		pages := captureAuthzWorld(t, "empty application event feed", query, http.StatusOK, 2)
		for _, response := range pages {
			var page openplatformbiz.EventFeedPage
			requireAuthzEventSuccess(t, json.Unmarshal(response.Body, &page))
			if page.HasMore || len(page.Items) != 0 || page.NextCursor == "" {
				t.Fatalf("unexpected empty event poll: %+v", page)
			}
		}
		return pages
	}
	workItems := newWorkItemTestService(db)
	empty := observeEmpty()
	hiddenOnly := createAuthzEventRecord(t, workItems, admin, project.ID, authzEventRestrictedType, "Only unavailable event")
	var hiddenPosition int64
	err = db.QueryRowContext(ctx, `SELECT position FROM event_outbox WHERE tenant_id=$1 AND project_id=$2
		AND event_type=$3 AND payload #>> '{resource,id}'=$4 AND NOT customer_visible`,
		admin.TenantID, project.ID, createdEvent, hiddenOnly.ID).Scan(&hiddenPosition)
	requireAuthzEventSuccess(t, err)
	if hiddenPosition <= 0 {
		t.Fatalf("hidden event did not advance the raw project tail: %d", hiddenPosition)
	}
	requireAuthzEventSuccess(t, testworld.Equal(empty, observeEmpty()))

	actual, err := query.Fetch(sub.StartCursor)
	requireAuthzEventSuccess(t, err)
	var hiddenTail openplatformbiz.EventFeedPage
	requireAuthzEventSuccess(t, json.Unmarshal(actual.Body, &hiddenTail))
	hiddenPoll := query
	hiddenPoll.InitialCursor = hiddenTail.NextCursor
	observeHiddenPoll := func() []testworld.Response {
		return captureAuthzWorld(t, "poll from a previously issued hidden watermark", hiddenPoll, http.StatusOK, 2)
	}
	beforeRemoval := observeHiddenPoll()
	removed, err := db.ExecContext(ctx, `DELETE FROM event_outbox WHERE (tenant_id,project_id,position)=($1,$2,$3)
		AND NOT customer_visible`, admin.TenantID, project.ID, hiddenPosition)
	requireAuthzEventSuccess(t, err)
	requireAuthzEventRows(t, removed, 1)
	requireAuthzEventSuccess(t, testworld.Equal(beforeRemoval, observeHiddenPoll()))

	first := createAuthzEventRecord(t, workItems, admin, project.ID, authzEventVisibleType, "First visible event")
	interleaved := createAuthzEventRecord(t, workItems, admin, project.ID, authzEventRestrictedType, "Expired unavailable event")
	second := createAuthzEventRecord(t, workItems, admin, project.ID, authzEventVisibleType, "Second visible event")
	third := createAuthzEventRecord(t, workItems, admin, project.ID, authzEventVisibleType, "Third visible event")
	trailing := createAuthzEventRecord(t, workItems, admin, project.ID, authzEventRestrictedType, "Trailing unavailable event")
	// Expiry handling must consider only the reader's event projection. The
	// trailing invisible event must not move the final opaque cursor's anchor.
	expiredResult, err := db.ExecContext(ctx, `UPDATE event_outbox SET occurred_at=occurred_at-interval '8 days'
		WHERE tenant_id=$1 AND project_id=$2 AND event_type=$3 AND payload #>> '{resource,id}'=$4
		AND NOT customer_visible`, admin.TenantID, project.ID, createdEvent, interleaved.ID)
	requireAuthzEventSuccess(t, err)
	requireAuthzEventRows(t, expiredResult, 1)
	var trailingVisible bool
	err = db.QueryRowContext(ctx, `SELECT customer_visible FROM event_outbox WHERE tenant_id=$1 AND project_id=$2
		AND event_type=$3 AND payload #>> '{resource,id}'=$4`,
		admin.TenantID, project.ID, createdEvent, trailing.ID).Scan(&trailingVisible)
	requireAuthzEventSuccess(t, err)
	if trailingVisible {
		t.Fatal("trailing event was not private at emission")
	}

	observe := func() []testworld.Response {
		t.Helper()
		want := []workitemmodel.Record{first, second, third}
		pages := captureAuthzWorld(t, "application event feed and terminal poll", query, http.StatusOK, len(want)+1)
		for i, record := range want {
			var page openplatformbiz.EventFeedPage
			requireAuthzEventSuccess(t, json.Unmarshal(pages[i].Body, &page))
			if page.HasMore != (i < len(want)-1) || len(page.Items) != 1 || page.Items[0].Resource.ID != record.ID ||
				page.Items[0].Type != createdEvent || page.Items[0].ProjectID != project.ID || page.NextCursor == "" {
				t.Fatalf("unexpected event page %d: %+v", i, page)
			}
		}
		var terminal openplatformbiz.EventFeedPage
		requireAuthzEventSuccess(t, json.Unmarshal(pages[len(want)].Body, &terminal))
		if terminal.HasMore || len(terminal.Items) != 0 || terminal.NextCursor == "" {
			t.Fatalf("unexpected terminal event poll: %+v", terminal)
		}
		return pages
	}
	withHidden := observe()
	// The native events came from a real write. Remove precisely the two
	// hidden outbox inputs while leaving subscribed visible events, privileges,
	// the token and its enrollment cursor unchanged.
	result, err := db.ExecContext(ctx, `DELETE FROM event_outbox WHERE tenant_id=$1 AND project_id=$2
		AND event_type=$3 AND payload #>> '{resource,id}' IN ($4,$5) AND NOT customer_visible`,
		admin.TenantID, project.ID, createdEvent, interleaved.ID, trailing.ID)
	requireAuthzEventSuccess(t, err)
	requireAuthzEventRows(t, result, 2)
	requireAuthzEventSuccess(t, testworld.Equal(withHidden, observe()))
}

func newAuthzEventProject(t *testing.T, spaces *definition.Service, name, restrictedVisibility string) (testworld.Actor, definitionmodel.Project) {
	t.Helper()
	admin := testworld.Actor{TenantID: schema.DemoTenantID, MemberID: schema.DemoMemberID}
	adminActor := definitionActorForAPITest(t, admin)
	space, err := spaces.CreateSpace(t.Context(), adminActor, name)
	requireAuthzEventSuccess(t, err)
	project, err := createDefinedProject(t.Context(), spaces, adminActor, configmodel.CreateProjectInput{
		Name: name, SpaceID: space.ID,
	}, configmodel.ProjectDefinition{Types: []configmodel.ProjectWorkItemType{
		{ID: authzEventVisibleType, Key: authzEventVisibleType, Name: "Visible work item"},
		{ID: authzEventRestrictedType, Key: authzEventRestrictedType, Name: "Restricted work item", Visibility: restrictedVisibility},
	}})
	requireAuthzEventSuccess(t, err)
	return admin, project
}

func createAuthzEventRecord(t *testing.T, workItems *workitemdata.Service, actor testworld.Actor, projectID, typeID, title string) workitemmodel.Record {
	t.Helper()
	item, err := createAPITestRecord(t, workItems, t.Context(), actor, projectID, workitemmodel.CreateWorkItemInput{TypeID: typeID, Title: title}, "")
	requireAuthzEventSuccess(t, err)
	return item
}

func newAuthzEventHTTPProbe(t *testing.T, db *sql.DB, identity *identitydata.Service, platform *openplatformdata.Service, notifications notificationbiz.Repo, tenantID, token string) func(string, string, any) testworld.Fetch {
	t.Helper()
	handler := kratoshttp.NewServer(kratoshttp.Timeout(10 * time.Second))
	requireAuthzEventSuccess(t, api.Register(handler, tenantHTTPConfig(db, api.Config{Identity: identity, OpenPlatform: platform, Notifications: notifications}, identity)))
	server := orgHTTPTestServer(t, handler, identity, tenantID)
	t.Cleanup(server.Close)
	h := configurationHTTP{t: t, ctx: t.Context(), server: server}
	return func(method, path string, body any) testworld.Fetch {
		return authzWorldFetch(h, method, "Bearer "+token, func(cursor string) (string, any) {
			if cursor == "" {
				return path, body
			}
			return path + "&cursor=" + url.QueryEscape(cursor), body
		})
	}
}

func requireAuthzEventSuccess(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func requireAuthzEventRows(t *testing.T, result sql.Result, expected int64) {
	t.Helper()
	rows, err := result.RowsAffected()
	requireAuthzEventSuccess(t, err)
	if rows != expected {
		t.Fatalf("fixture changed %d rows, want %d", rows, expected)
	}
}
