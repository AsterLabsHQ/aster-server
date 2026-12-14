package server_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/csv"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	automationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/automation/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	metricsquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/metrics"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	insightsproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/insights"
	projectproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/project"
	workitemproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/planning"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/notificationfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/openplatformfixture"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

type organizationFixture struct {
	http                                 configurationHTTP
	slug, projectID, chartPath, endpoint string
	member, admin, app                   string
	sharedIsAdmin                        bool
	all, public                          []string
	titles                               map[string]string
	notice                               notificationfixture.MemberNotification
}

func TestFoundationOrganizationIsolationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	identities := newIdentityTestService(db)
	definitions := newDefinitionTestService(db, identities)
	workItems := newWorkItemTestService(db)
	views := newViewsTestService(db)
	platform := openplatformfixture.New(db)
	automations := projectproviders.NewAutomationService(db)
	cfg, err := notificationfixture.NewChannelConfig(bytes.Repeat([]byte{7}, 32),
		"https://template.example/#/projects/{projectId}/work/{workItemId}")
	must(t, err)
	cfg = cfg.WithOrganizationOrigin(func(ctx context.Context, tx *sql.Tx, tenantID string) (string, error) {
		return identitydata.OrganizationOriginTx(ctx, tx, testOrgAddresses, tenantID)
	}).WithEndpointValidator(func(context.Context, string) error { return nil })
	notifications := projectproviders.NewNotificationService(platformdb.NewTxManager(db), cfg, planning.LoadRegionalHolidayLookupTx, workItems.Pipeline())
	handler := kratoshttp.NewServer()
	must(t, api.Register(handler, tenantHTTPConfig(db, api.Config{
		Identity: identities, OpenPlatform: platform, Notifications: notifications,
		WorkItemQuery: workitemproviders.NewWorkItemQueryReader(db), Metrics: insightsproviders.NewMetricsReader(db),
	}, identities)))

	// One personal account is the first organization's owner and only an
	// editor in the second. A token switch must not carry over the first role.
	createOwner := func(slug string) testworld.Actor {
		t.Helper()
		owner := authzWorldResult(identities.CreateTenant(ctx, identitydata.CreateTenantInput{
			Slug: slug, Name: slug, OwnerEmail: slug + "@example.test", OwnerName: "Owner",
		})).require(t)
		return testworld.Actor{TenantID: owner.TenantID, MemberID: owner.MemberID}
	}
	const alpha, beta = "foundation-alpha", "foundation-beta"
	first, second := createOwner(alpha), createOwner(beta)
	editor := testworld.Actor{TenantID: second.TenantID, MemberID: "beta-editor"}
	var attached bool
	must(t, db.QueryRowContext(ctx, `INSERT INTO tenant_members (tenant_id,id,user_id)
		SELECT $3,$4,user_id FROM tenant_members WHERE (tenant_id,id)=($1,$2)
		RETURNING user_id IS NOT NULL`, first.TenantID, first.MemberID, editor.TenantID, editor.MemberID).Scan(&attached))
	if !attached || first.MemberID == editor.MemberID || first.TenantID == editor.TenantID {
		t.Fatal("expected two distinct memberships of one personal account")
	}
	token := func(actor testworld.Actor) string {
		t.Helper()
		cred := authzWorldResult(identities.IssueMemberAccessToken(ctx, identityTestSubject(t, actor), actor.MemberID,
			identitybiz.IssueMemberAccessTokenInput{Name: "organization regression"})).require(t)
		return "Bearer " + cred.Token
	}
	const scheduleZone = "Asia/Shanghai"
	location := authzWorldResult(time.LoadLocation(scheduleZone)).require(t)
	start := time.Now().In(location).AddDate(0, 0, 1).Format(time.DateOnly)
	var due time.Time
	build := func(slug string, owner, recipient testworld.Actor, visible int) organizationFixture {
		t.Helper()
		server := orgHTTPTestServer(t, handler, identities, owner.TenantID)
		t.Cleanup(server.Close)
		admin := definitionActorForAPITest(t, owner)
		space := authzWorldResult(definitions.CreateSpace(ctx, admin, slug)).require(t)
		model := workItemDeliveryDefinition("world", "Item", "State")
		model.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{Export: &configmodel.WorkItemActionRule{ProjectEditors: true, Applications: true}}
		project := authzWorldResult(createDefinedProject(ctx, definitions, admin, configmodel.CreateProjectInput{Name: slug, SpaceID: space.ID}, model)).require(t)
		org := organizationFixture{
			http: configurationHTTP{t, ctx, server}, slug: slug, projectID: project.ID,
			endpoint: "https://bot.example/hooks/" + slug, admin: token(owner), sharedIsAdmin: recipient.MemberID == owner.MemberID,
			titles: make(map[string]string),
		}
		org.member = org.admin
		if !org.sharedIsAdmin {
			authzWorldResult(definitions.SetSpaceMember(ctx, admin, space.ID, recipient.MemberID, "member")).require(t)
			authzWorldResult(definitions.SetProjectMember(ctx, admin, project.ID, recipient.MemberID, "editor")).require(t)
			org.member = token(recipient)
		}
		world := authzWorkItemWorld{ctx: ctx, workItems: workItems, admin: owner, project: project, http: org.http}
		// Private rows before, between and after visible rows must neither
		// leave a gap at LIMIT 1 nor produce a cursor on the last visible row.
		for i := 0; i < visible+3; i++ {
			hidden := i == 0 || i == 2 || i == visible+2
			title := fmt.Sprintf("%02d-%s", i, slug)
			rec := world.ticket(title, "secret-"+slug, "1", hidden)
			org.titles[rec.ID] = title
			org.all = append(org.all, rec.ID)
			if !hidden {
				org.public = append(org.public, rec.ID)
			}
		}
		author := viewsActorForAPITest(t, owner)
		view := authzWorldResult(views.CreateView(ctx, author, project.ID, viewsmodel.ViewInput{Name: slug, TypeID: "ticket-world", Visibility: "shared", Mode: "metrics"})).require(t)
		chart := authzWorldResult(views.CreateProjectViewMetricChart(ctx, author, project.ID, view.ID, viewsmodel.MetricChartInput{
			Name: slug, Display: viewsmodel.MetricChartDisplay{Type: "indicator"},
			Query: viewsmodel.PanoramaMetricQueryInput{Measures: []viewsmodel.PanoramaMetricMeasure{{ID: "count", Operation: "count"}}},
		})).require(t)
		org.chartPath = "/open/v1/projects/" + project.ID + "/views/" + view.ID + "/charts/" + chart.ID
		credential := installMetricDigestExecutor(t, platform, owner, project)
		access := authzWorldResult(platform.IssueApplicationToken(ctx, owner.TenantID, credential.ClientID, credential.ClientSecret, []string{"work_items:read"})).require(t)
		org.app = "Bearer " + access.AccessToken
		channel := authzWorldResult(notifications.CreateSpaceNotificationChannel(ctx, identityTestSubject(t, owner), owner.RequestID, space.ID, notificationfixture.CreateNotificationChannelInput{
			Name: slug, Kind: "feishu_bot", EndpointURL: org.endpoint,
		})).require(t)
		input := automationmodel.AutomationRuleInput{
			Name: slug, Enabled: true, InstallationID: credential.Installation.ID,
			Trigger: automationmodel.AutomationTrigger{EventType: "automation.recurring_scheduled", Schedule: &automationmodel.AutomationSchedule{
				Frequency: "day", Every: 1, StartDate: start, LocalTime: "09:00", TimeZone: scheduleZone,
			}},
			Action: automationmodel.AutomationAction{Kind: "send_metric_digest", MemberIDs: []string{recipient.MemberID},
				Charts: []viewsmodel.MetricChartRef{{Kind: "project_view", ProjectID: project.ID, ViewID: view.ID, ChartID: chart.ID}}},
		}
		actor := metricDigestAutomationActor(t, owner)
		authzWorldResult(automations.PutAutomationRule(ctx, actor, project.ID, "inbox", input)).require(t)
		input.Action.MemberIDs, input.Action.ChannelID = nil, channel.Channel.ID
		authzWorldResult(automations.PutAutomationRule(ctx, actor, project.ID, "channel", input)).require(t)
		preview := authzWorldResult(automations.PreviewAutomationRule(ctx, actor, project.ID, "inbox", automationmodel.AutomationPreviewInput{})).require(t)
		if preview.ScheduledFor == nil || preview.Status != "would_apply" || (!due.IsZero() && !preview.ScheduledFor.Equal(due)) {
			t.Fatalf("expected a common schedule, got %+v", preview)
		}
		due = *preview.ScheduledFor
		return org
	}
	orgs := []organizationFixture{build(alpha, first, first, 2), build(beta, second, editor, 3)}
	for i, org := range orgs {
		other := orgs[1-i]
		org.checkReadScope(t, org.admin, true)
		if !org.sharedIsAdmin {
			org.checkReadScope(t, org.member, false)
		}
		org.checkReadScope(t, org.app, false)
		for _, foreign := range []string{other.member, other.app} {
			org.http.request(http.MethodPost, "/open/v1/projects/"+org.projectID+"/records:query", foreign, workitemquery.RecordQueryInput{}, http.StatusUnauthorized)
			org.http.request(http.MethodPost, "/open/v1/projects/"+org.projectID+"/records:export", foreign, workitemquery.RecordExportInput{Columns: []string{"__id"}}, http.StatusUnauthorized)
			org.http.request(http.MethodPost, org.chartPath+":query", foreign, nil, http.StatusUnauthorized)
		}
		for _, local := range []string{org.member, org.app} {
			foreignRoot := "/open/v1/projects/" + other.projectID
			org.http.request(http.MethodPost, foreignRoot+"/records:query", local, workitemquery.RecordQueryInput{}, http.StatusNotFound)
			org.http.request(http.MethodPost, foreignRoot+"/records:export", local, workitemquery.RecordExportInput{Columns: []string{"__id"}}, http.StatusNotFound)
			org.http.request(http.MethodPost, other.chartPath+":query", local, nil, http.StatusNotFound)
		}
	}

	// Identical rule IDs and due times must produce four independent
	// occurrences even though the scheduler polls all tenants together.
	for i := 0; i <= 4; i++ {
		if worked := authzWorldResult(automations.RunNextMetricDigestAutomation(ctx, due)).require(t); worked != (i < 4) {
			t.Fatalf("digest scheduler poll %d returned %v", i, worked)
		}
	}
	for i, org := range orgs {
		page := configurationHTTPDecode[notificationfixture.MemberNotificationPage](org.http, http.MethodGet, "/open/v1/me/notifications?kind=metric_digest", org.member, nil, http.StatusOK)
		if len(page.Items) != 1 || page.UnreadCount != 1 || page.Items[0].ProjectID != org.projectID || page.Items[0].Content == nil || page.Items[0].Content.Title != org.slug {
			t.Fatalf("%s inbox crossed organization boundary: %+v", org.slug, page)
		}
		orgs[i].notice = page.Items[0]
	}
	for i, org := range orgs {
		other := orgs[1-i]
		path := org.notice.Content.DigestURL
		org.http.request(http.MethodGet, path, other.member, nil, http.StatusUnauthorized)
		org.http.expectProblem(http.MethodGet, other.notice.Content.DigestURL, org.member, nil, http.StatusNotFound, "member_notification_not_found")
		content := configurationHTTPDecode[notificationfixture.NotificationContent](org.http, http.MethodGet, path, org.member, nil, http.StatusOK)
		org.checkDigest(t, content, org.sharedIsAdmin)
	}
	orgs[0].http.request(http.MethodPost, "/open/v1/me/notifications/"+orgs[0].notice.ID+":read", orgs[0].member,
		map[string]int{"mergeCount": orgs[0].notice.MergeCount}, http.StatusOK)
	for i, org := range orgs {
		count := configurationHTTPDecode[struct {
			UnreadCount int `json:"unreadCount"`
		}](org.http, http.MethodGet,
			"/open/v1/me/notifications/unread-count?kind=metric_digest", org.member, nil, http.StatusOK)
		if count.UnreadCount != i {
			t.Fatalf("%s read state crossed membership boundary: %d", org.slug, count.UnreadCount)
		}
	}
	pending := map[string]organizationFixture{orgs[0].endpoint: orgs[0], orgs[1].endpoint: orgs[1]}
	sender := notificationfixture.SenderFunc(func(_ context.Context, kind, target string, _ []byte, _ string, content notificationfixture.NotificationContent) openplatformfixture.WebhookDeliveryResult {
		org, ok := pending[target]
		if !ok || kind != "feishu_bot" {
			t.Fatalf("unexpected or duplicate delivery to %q", target)
		}
		delete(pending, target)
		org.checkDigest(t, content, false)
		return openplatformfixture.WebhookDeliveryResult{StatusCode: http.StatusNoContent}
	})
	for i := 0; i <= 2; i++ {
		if worked := authzWorldResult(notifications.RunNextNotificationChannelDelivery(ctx, sender)).require(t); worked != (i < 2) {
			t.Fatalf("channel worker poll %d returned %v", i, worked)
		}
	}
	if len(pending) != 0 {
		t.Fatal("not all organizations received a channel digest")
	}
}

func (org organizationFixture) checkReadScope(t *testing.T, token string, elevated bool) {
	t.Helper()
	want := org.public
	if elevated {
		want = org.all
	}
	root := "/open/v1/projects/" + org.projectID
	var cursor string
	for i, id := range want {
		page := configurationHTTPDecode[workitemquery.RecordQueryPage](org.http, http.MethodPost, root+"/records:query", token, workitemquery.RecordQueryInput{
			FieldIDs: &[]string{"notes-world", "state-world"}, Limit: 1, Sort: "title_asc", Cursor: cursor,
		}, http.StatusOK)
		if len(page.Items) != 1 || page.Items[0].ID != id || page.Items[0].Title != org.titles[id] || (page.NextCursor != "") != (i+1 < len(want)) {
			t.Fatalf("%s page %d: expected %s with authorized continuation, got %+v", org.slug, i, id, page)
		}
		note, present := page.Items[0].Values["notes-world"]
		if elevated != present || (present && string(note) != strconv.Quote("secret-"+org.slug)) {
			t.Fatalf("%s page %d wrong note visibility: %s", org.slug, i, note)
		}
		cursor = page.NextCursor
	}
	data := org.http.request(http.MethodPost, root+"/records:export", token, workitemquery.RecordExportInput{
		Query: &workitemquery.RecordQueryInput{Sort: "title_asc"}, Columns: []string{"__id", "__title", "notes-world"},
	}, http.StatusOK)
	rows, err := csv.NewReader(bytes.NewReader(data)).ReadAll()
	must(t, err)
	if len(rows) != len(want)+1 {
		t.Fatalf("%s wrong exported row count: %d", org.slug, len(rows)-1)
	}
	wantNote := ""
	if elevated {
		wantNote = "secret-" + org.slug
	}
	for i, id := range want {
		row := rows[i+1]
		if !slices.Equal(row, []string{id, org.titles[id], wantNote}) {
			t.Fatalf("%s unexpected export for %s: %q", org.slug, id, row)
		}
	}
	result := configurationHTTPDecode[metricsquery.ProjectViewMetricResult](org.http, http.MethodPost, org.chartPath+":query", token, nil, http.StatusOK)
	if len(result.Buckets) != 1 || result.Buckets[0].RowCount != int64(len(want)) || result.Buckets[0].Values["count"] == nil || *result.Buckets[0].Values["count"] != strconv.Itoa(len(want)) {
		t.Fatalf("%s aggregate includes unauthorized rows or loses authorized rows: %+v", org.slug, result.Buckets)
	}
}

func (org organizationFixture) checkDigest(t *testing.T, content notificationfixture.NotificationContent, elevated bool) {
	t.Helper()
	want := len(org.public)
	if elevated {
		want = len(org.all)
	}
	if content.Title != org.slug || content.MetricDigest == nil || len(content.MetricDigest.Charts) != 1 {
		t.Fatalf("%s invalid digest: %+v", org.slug, content)
	}
	chart := content.MetricDigest.Charts[0]
	if !chart.Available || chart.Name != org.slug || !slices.Equal(chart.Columns, []string{"row_count", "metric:count"}) ||
		len(chart.Rows) != 1 || len(chart.Rows[0]) != 2 {
		t.Fatalf("%s invalid digest chart: %+v", org.slug, chart)
	}
	for i, cell := range chart.Rows[0] {
		if cell == nil || *cell != strconv.Itoa(want) {
			t.Fatalf("%s wrong digest audience for %s (expected %d records)", org.slug, chart.Columns[i], want)
		}
	}
	if wantURL := "https://" + orgTestHost(org.slug) + org.chartPath; chart.URL != wantURL {
		t.Errorf("chart address %q, want %q", chart.URL, wantURL)
	}
}
