package server_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"regexp"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
	yaml "gopkg.in/yaml.v3"

	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	platformschema "github.com/AsterLabsHQ/aster-server/internal/data/schema"
	searchdata "github.com/AsterLabsHQ/aster-server/internal/data/search"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/identityfixture"
)

func TestNativeWorkItemHTTPOnPostgres(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 45*time.Second)
	defer cancel()
	db := nativeHTTPTestDB(t, ctx)
	identity := newIdentityTestService(db)
	principal := testworld.Actor{TenantID: platformschema.DemoTenantID, MemberID: platformschema.DemoMemberID}
	if err := identityfixture.BootstrapTenantAdmin(ctx, db, principal.TenantID, principal.MemberID); err != nil {
		t.Fatal(err)
	}
	credential, err := identity.IssueMemberAccessToken(ctx, identityTestSubject(t, principal), principal.MemberID, identitybiz.IssueMemberAccessTokenInput{
		Name: "Native work item HTTP fixture",
	})
	if err != nil {
		t.Fatal(err)
	}
	memberToken := credential.Token
	var accessLogs bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&accessLogs, nil)).With("service", "ones", "component", "api")
	handler := kratoshttp.NewServer(kratoshttp.Timeout(10*time.Second), kratoshttp.Filter(api.AccessLogFilter(logger)))
	if err := api.Register(handler, tenantHTTPConfig(db, api.Config{Identity: identity, OpenPlatform: newOpenPlatformTestService(db), WorkItem: newWorkItemTestService(db)}, identity)); err != nil {
		t.Fatal(err)
	}
	server := orgHTTPTestServer(t, handler, identity, principal.TenantID)
	defer server.Close()

	sendResponse := func(method, path, auth, body string, headers map[string]string, status int) ([]byte, http.Header) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, server.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for key, value := range headers {
			req.Header.Set(key, value)
		}
		response, err := server.Client().Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer response.Body.Close()
		result, err := io.ReadAll(io.LimitReader(response.Body, 4<<20))
		if err != nil {
			t.Fatal(err)
		}
		if response.StatusCode != status {
			var problem struct {
				Code  string `json:"code"`
				Error string `json:"error"`
			}
			_ = json.Unmarshal(result, &problem)
			t.Fatalf("%s %s returned %d, want %d (code=%q, oauth_error=%q)", method, path, response.StatusCode, status, problem.Code, problem.Error)
		}
		return result, response.Header
	}
	send := func(method, path, auth, body string, headers map[string]string, status int) []byte {
		t.Helper()
		result, _ := sendResponse(method, path, auth, body, headers, status)
		return result
	}
	read := func(raw []byte, result any) {
		t.Helper()
		if err := json.Unmarshal(raw, result); err != nil {
			t.Fatal(err)
		}
	}
	body := func(data any) string {
		t.Helper()
		b, err := json.Marshal(data)
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	problem := func(raw []byte, code string) {
		t.Helper()
		var result struct {
			Code      string `json:"code"`
			RequestID string `json:"requestId"`
		}
		read(raw, &result)
		if result.Code != code || result.RequestID == "" {
			t.Fatalf("expected structured %q problem, got %+v", code, result)
		}
	}

	const projectID = platformschema.DemoProjectID
	member := "Bearer " + memberToken
	const records = "/open/v1/projects/" + projectID + "/records"
	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead, openplatformbiz.ApplicationScopeEventsRead, openplatformbiz.ApplicationScopeEventsManage}

	var application openplatformbiz.Application
	read(send(http.MethodPost, "/open/v1/applications", member, body(openplatformbiz.CreateApplicationInput{
		Name: "Native identity HTTP reader", Visibility: "private", Scopes: scopes,
	}), nil, http.StatusCreated), &application)
	var installation openplatformbiz.ApplicationInstallationCredential
	read(send(http.MethodPost, "/open/v1/application-installations", member, body(openplatformbiz.InstallApplicationInput{
		ApplicationID: application.ID, Scopes: scopes,
	}), nil, http.StatusCreated), &installation)
	send(http.MethodPut, "/open/v1/application-installations/"+installation.Installation.ID+"/projects/"+projectID,
		member, `{"role":"viewer","automationAssign":false}`, nil, http.StatusOK)
	basic := new(http.Request)
	basic.Header = make(http.Header)
	basic.SetBasicAuth(installation.ClientID, installation.ClientSecret)
	var token openplatformbiz.ApplicationAccessToken
	read(send(http.MethodPost, "/oauth/token", basic.Header.Get("Authorization"), "grant_type=client_credentials",
		map[string]string{"Content-Type": "application/x-www-form-urlencoded"}, http.StatusOK), &token)
	app := "Bearer " + token.AccessToken

	var feed struct {
		Subscription openplatformbiz.EventSubscription `json:"subscription"`
	}
	read(send(http.MethodPost, "/open/v1/subscriptions", app, body(openplatformbiz.CreateEventSubscriptionInput{
		InstallationID: installation.Installation.ID, ProjectID: projectID,
		EventTypes: []string{"work_item.created", "work_item.updated", "work_item.linked", "work_item.deleted", "work_item.recovered"},
	}), nil, http.StatusCreated), &feed)

	const rootBody = `{"typeId":"shot","title":"HTTP root shot","values":{"shot_code":"HTTP-001"}}`
	key := map[string]string{"Idempotency-Key": "native-http-root"}
	var root, replay, child, peer workitembiz.WorkItemSnapshot
	read(send(http.MethodPost, records, member, rootBody, key, http.StatusCreated), &root)
	read(send(http.MethodPost, records, member, rootBody, key, http.StatusCreated), &replay)
	if root.ID != replay.ID || !root.Revision.Valid() || root.Revision != replay.Revision {
		t.Fatal("HTTP create replay changed identity or revision")
	}
	const taskTitle = "private HTTP deletion fixture title"
	read(send(http.MethodPost, records, member, body(workitemmodel.CreateWorkItemInput{
		TypeID: "task", Title: taskTitle, OwnerID: root.ID,
	}), nil, http.StatusCreated), &child)
	read(send(http.MethodPost, records, member, `{"typeId":"shot","title":"HTTP peer shot"}`, nil, http.StatusCreated), &peer)
	for _, record := range []workitembiz.WorkItemSnapshot{root, child, peer} {
		parsed, err := uuid.Parse(record.ID)
		if err != nil || parsed.Version() != 7 || parsed.Variant() != uuid.RFC4122 || parsed.String() != record.ID {
			t.Fatalf("noncanonical work item ID %q", record.ID)
		}
	}
	if child.OwnerID != root.ID || string(root.Values["shot_code"]) != `"HTTP-001"` {
		t.Fatalf("incorrect owner or business code in HTTP response: child owner=%q", child.OwnerID)
	}

	compileNativeWorkItemContract(t, send(http.MethodGet, "/open/v1/openapi.yaml", "", "", nil, http.StatusOK), root.ID)

	for _, invalidID := range []string{"HTTP-001", uuid.NewString(), strings.ToUpper(root.ID)} {
		problem(send(http.MethodGet, records+"/"+invalidID, member, "", nil, http.StatusBadRequest), "invalid_path")
	}
	problem(send(http.MethodGet, records+"/"+root.ID, "", "", nil, http.StatusUnauthorized), "unauthenticated")
	problem(send(http.MethodPost, records, member, `{"typeId":"task","title":"Invalid owner","ownerId":"HTTP-001"}`,
		nil, http.StatusBadRequest), "invalid_identifier")
	var childDetail workitembiz.WorkItemSnapshot
	read(send(http.MethodGet, records+"/"+child.ID, app, "", nil, http.StatusOK), &childDetail)
	if childDetail.ID != child.ID || childDetail.OwnerID != root.ID {
		t.Fatalf("customer lookup returned another task or owner: %q / %q", childDetail.ID, childDetail.OwnerID)
	}

	var updated workitembiz.WorkItemSnapshot
	title := "HTTP root updated"
	read(send(http.MethodPatch, records+"/"+root.ID, member, body(workitembiz.UpdateWorkItemInput{Revision: root.Revision, Title: &title}), nil, http.StatusOK), &updated)
	if updated.ID != root.ID || !updated.Revision.Valid() || updated.Revision == root.Revision {
		t.Fatal("HTTP update changed system identity or did not advance revision")
	}
	// Retrying the creation after a later edit keeps the creation snapshot and
	// cannot issue an update token for newer state that this receipt never read.
	read(send(http.MethodPost, records, member, rootBody, key, http.StatusCreated), &replay)
	if replay.ID != root.ID || replay.Title != root.Title || replay.Revision != root.Revision || replay.Revision == updated.Revision {
		t.Fatal("create replay changed the original snapshot or refreshed its precondition")
	}
	problem(send(http.MethodPatch, records+"/"+root.ID, member, body(workitembiz.UpdateWorkItemInput{
		Revision: replay.Revision, Title: &title,
	}), nil, http.StatusConflict), "stale_revision")
	linksPath := "/open/v1/projects/" + projectID + "/links"
	problem(send(http.MethodPost, linksPath, member, body(workitemmodel.CreateLinkInput{
		RelationID: "shot_reference", SourceID: "HTTP-001", TargetID: peer.ID,
	}), nil, http.StatusBadRequest), "invalid_identifier")
	send(http.MethodPost, linksPath, member, body(workitemmodel.CreateLinkInput{
		RelationID: "shot_reference", SourceID: root.ID, TargetID: peer.ID,
	}), nil, http.StatusCreated)
	var links recordLinkHTTPPage
	read(send(http.MethodGet, records+"/"+root.ID+"/links", app, "", nil, http.StatusOK), &links)
	if len(links.Items) != 1 || links.Items[0].Record.ID != peer.ID {
		t.Fatalf("wrong HTTP link result: %+v", links.Items)
	}

	var memberChild workitembiz.WorkItemSnapshot
	read(send(http.MethodGet, records+"/"+child.ID, member, "", nil, http.StatusOK), &memberChild)
	var childLifecycleRevision int64
	if err := db.QueryRowContext(ctx, `SELECT revision FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		platformschema.DemoTenantID, projectID, child.ID).Scan(&childLifecycleRevision); err != nil {
		t.Fatal(err)
	}
	childRevisionBeforeDelete := childDetail.Revision
	const callerRequestID = "untrusted-delete-request-id"
	deletePath := records + "/" + child.ID
	_, deleteHeaders := sendResponse(http.MethodDelete, deletePath+"?revision="+string(memberChild.Revision), member, "",
		map[string]string{"X-Request-ID": callerRequestID}, http.StatusNoContent)
	requestID := deleteHeaders.Get("X-Request-ID")
	if !regexp.MustCompile(`^[0-9a-f]{32}$`).MatchString(requestID) {
		t.Fatal("delete did not return a server-generated request ID")
	}
	var deleteEventID, deleteActor string
	if err := db.QueryRowContext(ctx, `SELECT a.id, a.actor_member_id FROM audit_events a
		JOIN event_outbox o ON (o.tenant_id,o.project_id,o.event_id)=(a.tenant_id,a.project_id,a.id)
		WHERE (a.tenant_id,a.project_id,a.resource_type,a.resource_id,a.resource_revision,a.request_id)=($1,$2,'work_item',$3,$4,$5)
		AND a.event_type='work_item.deleted' AND o.event_type=a.event_type AND o.customer_visible
		AND o.customer_payload->>'event_id'=a.id`, platformschema.DemoTenantID, projectID, child.ID, childLifecycleRevision+1, requestID).
		Scan(&deleteEventID, &deleteActor); err != nil || deleteActor != platformschema.DemoMemberID || deleteEventID == "" {
		t.Fatalf("delete request did not correlate with the durable audit and customer outbox: actor=%q err=%v", deleteActor, err)
	}
	send(http.MethodGet, records+"/"+child.ID, app, "", nil, http.StatusNotFound)
	var restored workitembiz.RecordRecycleBinEntry
	var recycled workitembiz.RecordRecycleBinPage
	read(send(http.MethodGet, "/open/v1/projects/"+projectID+"/record-recycle-bin", member, "", nil, http.StatusOK), &recycled)
	var recoveryRevision workitemmodel.WorkItemRevision
	for _, item := range recycled.Items {
		if item.ID == child.ID {
			recoveryRevision = item.Revision
			break
		}
	}
	if !recoveryRevision.Valid() || recoveryRevision == memberChild.Revision {
		t.Fatal("recycle bin omitted the eligible work item's recovery precondition")
	}
	read(send(http.MethodPost, "/open/v1/projects/"+projectID+"/record-recycle-bin/"+child.ID+":restore",
		member, body(map[string]workitemmodel.WorkItemRevision{"revision": recoveryRevision}), nil, http.StatusOK), &restored)
	read(send(http.MethodGet, records+"/"+child.ID, member, "", nil, http.StatusOK), &memberChild)
	if restored.ID != child.ID || !restored.Revision.Valid() || restored.Revision != memberChild.Revision {
		t.Fatal("HTTP recycle recovery changed identity or left an incorrect revision")
	}
	read(send(http.MethodGet, records+"/"+child.ID, app, "", nil, http.StatusOK), &childDetail)
	if childDetail.ID != child.ID || !childDetail.Revision.Valid() || childDetail.Revision == childRevisionBeforeDelete || childDetail.OwnerID != root.ID {
		t.Fatal("customer lookup did not return the restored task at its original identity")
	}

	var emitted openplatformbiz.EventFeedPage
	read(send(http.MethodGet, "/open/v1/subscriptions/"+feed.Subscription.ID+"/events", app, "", nil, http.StatusOK), &emitted)
	expected := map[string]string{
		"work_item.created": child.ID, "work_item.updated": root.ID,
		"work_item.deleted": child.ID, "work_item.recovered": child.ID,
	}
	seenLink := false
	for _, event := range emitted.Items {
		if event.Type == "work_item.deleted" {
			var deletedAt time.Time
			if event.ID != deleteEventID || event.TenantID != platformschema.DemoTenantID || event.ProjectID != projectID ||
				event.Resource.Revision != 0 || len(event.Data) != 1 ||
				json.Unmarshal(event.Data["deletedAt"], &deletedAt) != nil || deletedAt.IsZero() {
				t.Fatal("subscribed deletion did not match the durable audit event or lifecycle metadata")
			}
			wire := body(event)
			if strings.Contains(wire, requestID) || strings.Contains(wire, `"memberId"`) ||
				strings.Contains(wire, `"revision"`) || strings.Contains(wire, taskTitle) {
				t.Fatal("subscribed deletion exposed private correlation or task metadata")
			}
		}
		if event.Resource.Type == "work_item" && expected[event.Type] == event.Resource.ID {
			delete(expected, event.Type)
		}
		if event.Type == "work_item.linked" && event.Resource.Type == "record_link" &&
			string(event.Data["sourceId"]) == body(root.ID) && string(event.Data["targetId"]) == body(peer.ID) {
			seenLink = true
		}
	}
	if len(expected) != 0 || !seenLink {
		t.Fatalf("customer feed did not retain work item and link IDs: missing=%v link=%v", expected, seenLink)
	}
	// Close waits for the handlers and their deferred access logs before reading the buffer.
	server.Close()
	assertNativeDeleteAccessLog(t, accessLogs.Bytes(), requestID, projectID, child.ID,
		[]string{deletePath, "?revision=", memberToken, token.AccessToken, callerRequestID, taskTitle})
	var storedID, storageType string
	if err := db.QueryRowContext(ctx, `SELECT id, pg_typeof(id)::text FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		platformschema.DemoTenantID, projectID, child.ID).Scan(&storedID, &storageType); err != nil || storedID != child.ID || storageType != "uuid" {
		t.Fatalf("work item did not retain native database identity: type=%q err=%v", storageType, err)
	}
}

func assertNativeDeleteAccessLog(t *testing.T, raw []byte, requestID, projectID, recordID string, private []string) {
	t.Helper()
	for _, value := range private {
		if value != "" && bytes.Contains(raw, []byte(value)) {
			t.Fatal("access log contains raw request or private task data")
		}
	}
	count := 0
	for _, line := range bytes.Split(bytes.TrimSpace(raw), []byte{'\n'}) {
		var entry map[string]any
		if err := json.Unmarshal(line, &entry); err != nil {
			t.Fatalf("access log is not structured JSON: %v", err)
		}
		if entry["request_id"] != requestID {
			continue
		}
		count++
		if entry["service"] != "ones" || entry["component"] != "api" || entry["event"] != "http.request.completed" ||
			entry["method"] != http.MethodDelete || entry["route"] != "/open/v1/projects/{projectId}/records/{recordId}" ||
			entry["status"] != float64(http.StatusNoContent) || entry["actor_kind"] != "member" ||
			entry["member_id"] != platformschema.DemoMemberID || entry["tenant_id"] != platformschema.DemoTenantID ||
			entry["project_id"] != projectID || entry["record_id"] != recordID {
			t.Fatal("correlated DELETE access log has incorrect route, status, actor, or typed resource fields")
		}
	}
	if count != 1 {
		t.Fatalf("expected one access log for the DELETE request, got %d", count)
	}
}

func compileNativeWorkItemContract(t *testing.T, raw []byte, id string) {
	t.Helper()
	var document struct {
		Components struct {
			Schemas map[string]struct {
				Format  string
				Pattern string
			}
		}
		Paths map[string]struct {
			Parameters []struct {
				Name   string
				Schema struct {
					Ref string `yaml:"$ref"`
				}
			}
		}
	}
	if err := yaml.Unmarshal(raw, &document); err != nil {
		t.Fatal(err)
	}
	spec := document.Components.Schemas["WorkItemId"]
	pattern, err := regexp.Compile(spec.Pattern)
	if spec.Format != "uuid" || spec.Pattern == "" || err != nil ||
		!pattern.MatchString(id) || pattern.MatchString("HTTP-001") || pattern.MatchString(uuid.NewString()) {
		t.Fatalf("served OpenAPI has an incorrect work item ID schema: %+v, %v", spec, err)
	}
	for _, param := range document.Paths["/open/v1/projects/{projectId}/records/{recordId}"].Parameters {
		if param.Name == "recordId" && param.Schema.Ref == "#/components/schemas/WorkItemId" {
			return
		}
	}
	t.Fatal("served OpenAPI record path does not reference WorkItemId")
}

func nativeHTTPTestDB(t *testing.T, ctx context.Context) *sql.DB {
	t.Helper()
	dsn := os.Getenv("ONES_TEST_DATABASE_URL")
	if dsn == "" {
		t.Skip("set ONES_TEST_DATABASE_URL to enable the PostgreSQL HTTP test")
	}
	config, err := pgx.ParseConfig(dsn)
	if err != nil {
		t.Fatal("invalid PostgreSQL test configuration")
	}
	admin := stdlib.OpenDB(*config)
	t.Cleanup(func() { admin.Close() })
	schema := pgx.Identifier{fmt.Sprintf("ones_http_%d", time.Now().UnixNano())}.Sanitize()
	if _, err := admin.ExecContext(ctx, "CREATE SCHEMA "+schema); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if _, err := admin.ExecContext(cleanup, "DROP SCHEMA "+schema+" CASCADE"); err != nil {
			t.Error(err)
		}
	})
	config.RuntimeParams["search_path"] = schema
	db := stdlib.OpenDB(*config)
	t.Cleanup(func() { db.Close() })
	if err := platformschema.Migrate(ctx, db); err != nil {
		t.Fatal(err)
	}
	searchWriter := searchdata.Writer()
	if err := platformschema.SeedDemo(ctx, db,
		func(ctx context.Context, tx *sql.Tx) error {
			return searchWriter.SeedDemoRecordDocuments(ctx, tx, platformschema.DemoTenantID, platformschema.DemoProjectID)
		},
		func(ctx context.Context, tx *sql.Tx) error {
			return searchWriter.SeedDemoCatalogDocuments(ctx, tx, platformschema.DemoTenantID, platformschema.DemoProjectID)
		},
	); err != nil {
		t.Fatal(err)
	}
	return db
}
