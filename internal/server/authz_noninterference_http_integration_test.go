package server_test

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	definitionmodel "github.com/AsterLabsHQ/aster-server/internal/biz/definition/model"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	planningbiz "github.com/AsterLabsHQ/aster-server/internal/biz/planning"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	reviewbiz "github.com/AsterLabsHQ/aster-server/internal/biz/review"
	searchbiz "github.com/AsterLabsHQ/aster-server/internal/biz/search"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/assembly/identity/agents"
	workitemproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/workitem"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/definition"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	importexportdata "github.com/AsterLabsHQ/aster-server/internal/data/importexport"
	openplatformdata "github.com/AsterLabsHQ/aster-server/internal/data/openplatform"
	planningdata "github.com/AsterLabsHQ/aster-server/internal/data/planning"
	querysearch "github.com/AsterLabsHQ/aster-server/internal/data/query/search"
	workitemdata "github.com/AsterLabsHQ/aster-server/internal/data/workitem"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/datafixture"
)

type authzWorkItemWorld struct {
	ctx         context.Context
	db          *sql.DB
	definitions *definition.Service
	identity    *identitydata.Service
	importer    *importexportdata.Service
	workItems   *workitemdata.Service
	planning    *planningdata.Service
	platform    *openplatformdata.Service
	admin       testworld.Actor
	adminActor  definitionbiz.Actor
	editor      testworld.Actor
	project     definitionmodel.Project
	owner       string
	reader      string
	readOnly    string
	http        configurationHTTP
}

func newAuthzWorkItemWorld(t *testing.T, options ...kratoshttp.ServerOption) authzWorkItemWorld {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 2*time.Minute)
	t.Cleanup(cancel)
	db := workItemConfigurationHTTPDB(t, ctx)
	identity := newIdentityTestService(db)
	agentService := agents.NewAgentService(platformdb.NewTxManager(db))
	workItems := datafixture.NewWorkItemService(platformdb.NewTxManager(db), datafixture.NewCrossSpaceService(db).Hooks(),
		workitemdata.WithAgentRuns(agentService))
	importer := datafixture.NewImportExportService(platformdb.NewTxManager(db), workItems, datafixture.NewCrossSpaceService(db).Hooks())
	platform := newOpenPlatformTestService(db)
	tenant := authzWorldResult(identity.CreateTenant(ctx, identitydata.CreateTenantInput{
		Slug: "noninterference", Name: "授权观察测试", OwnerLogin: "world-admin", OwnerName: "测试管理员",
	})).require(t)
	admin := testworld.Actor{TenantID: tenant.TenantID, MemberID: tenant.MemberID}
	addMember := func(name string) testworld.Actor {
		t.Helper()
		member := authzWorldResult(identity.CreateTenantMember(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantMemberInput{
			Kind: "human", Name: name, Login: name,
		})).require(t)
		return testworld.Actor{TenantID: admin.TenantID, MemberID: member.ID}
	}
	editor, viewer := addMember("world-editor"), addMember("world-viewer")
	definitions := newDefinitionTestService(db, identity)
	adminActor := definitionActorForAPITest(t, admin)
	space := authzWorldResult(definitions.CreateSpace(ctx, adminActor, "授权观察空间")).require(t)
	projectDef := workItemDeliveryDefinition("world", "交付条目", "公开填写说明")
	projectDef.Types[0].ActionPolicy = &configmodel.WorkItemActionPolicy{
		Export: &configmodel.WorkItemActionRule{ProjectEditors: true}, Recover: &configmodel.WorkItemActionRule{ProjectEditors: true},
	}
	projectDef.Types = append(projectDef.Types,
		configmodel.ProjectWorkItemType{ID: "public-plan-task", Key: "public-plan-task", Name: "公开工序", IsTask: true},
		configmodel.ProjectWorkItemType{ID: "private-plan-task", Key: "private-plan-task", Name: "隐私工序", IsTask: true, Visibility: "participants"},
	)
	project := authzWorldResult(createDefinedProject(ctx, definitions, adminActor, configmodel.CreateProjectInput{Name: "授权观察项目", SpaceID: space.ID}, projectDef)).require(t)
	for _, grant := range []struct {
		actor testworld.Actor
		role  string
	}{{editor, "editor"}, {viewer, "viewer"}} {
		authzWorldResult(definitions.SetSpaceMember(ctx, definitionActorForAPITest(t, admin), space.ID, grant.actor.MemberID, "member")).require(t)
		authzWorldResult(definitions.SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, grant.actor.MemberID, grant.role)).require(t)
	}
	auth := func(actor testworld.Actor) string {
		t.Helper()
		token := authzWorldResult(identity.IssueMemberAccessToken(ctx, identityTestSubject(t, actor), actor.MemberID, identitybiz.IssueMemberAccessTokenInput{
			Name: "Authorization observation fixture",
		})).require(t)
		return "Bearer " + token.Token
	}
	serverOptions := append([]kratoshttp.ServerOption{kratoshttp.Timeout(10 * time.Second)}, options...)
	handler := kratoshttp.NewServer(serverOptions...)
	planningTx := platformdb.NewTxManager(db)
	planningSvc := datafixture.NewPlanningService(planningTx, nil)
	if err := api.Register(handler, tenantHTTPConfig(db, api.Config{
		HealthCheck: db.PingContext,
		Identity:    identity, Definition: definitions,
		Agents: agentService, AgentTools: agentService,
		OpenPlatform: platform, Planning: planningbiz.NewUsecase(planningSvc),
		Views: datafixture.NewViewsReader(db), ViewsWrite: newViewsTestService(db),
		Schedule: datafixture.NewScheduleReader(db), Search: datafixture.NewSearchReader(db), SearchWriter: datafixture.NewSearchWriter(db),
		Panorama: datafixture.NewPanoramaReader(db), Metrics: datafixture.NewMetricsReader(db),
		WorkItemQuery: datafixture.NewWorkItemQueryReader(db), WorkItem: workItems, ImportExport: importer,
		WorkItemBatches: workItems, WorkItemPresets: workItems, WorkItemSelection: workItems, AgentWorkItems: workItems,
		WorkItemProjects: workitemproviders.NewProjectReader(planningTx),
		DelegatedQuery:   workitemproviders.NewDelegatedReader(planningTx),
		Review:           reviewbiz.NewUsecase(workitemproviders.NewReviewRepo(platformdb.NewTxManager(db), workItems)),
	}, identity)); err != nil {
		t.Fatal(err)
	}
	server := orgHTTPTestServer(t, handler, identity, tenant.TenantID)
	t.Cleanup(server.Close)
	return authzWorkItemWorld{
		ctx: ctx, db: db, definitions: definitions, identity: identity, importer: importer, workItems: workItems, planning: planningSvc, platform: platform, admin: admin, adminActor: adminActor, editor: editor, project: project,
		owner: auth(admin), reader: auth(editor), readOnly: auth(viewer), http: configurationHTTP{t, ctx, server},
	}
}

type authzWorldCall[T any] struct {
	value T
	err   error
}

func authzWorldResult[T any](value T, err error) authzWorldCall[T] {
	return authzWorldCall[T]{value: value, err: err}
}

func (call authzWorldCall[T]) require(t *testing.T) T {
	t.Helper()
	if call.err != nil {
		t.Fatal(call.err)
	}
	return call.value
}

func (world authzWorkItemWorld) ticket(title, note, rank string, hidden bool) workitemmodel.Record {
	world.http.t.Helper()
	return authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, world.project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "ticket-world", Title: title,
		Values: map[string]json.RawMessage{
			"state-world":   json.RawMessage(`"done-world"`),
			"notes-world":   json.RawMessage(fmt.Sprintf("%q", note)),
			"private-world": json.RawMessage(fmt.Sprintf("%t", hidden)),
			"rank-world":    json.RawMessage(rank),
		},
	}, "")).require(world.http.t)
}

func (world authzWorkItemWorld) delete(record workitemmodel.Record) {
	world.http.t.Helper()
	adminActor := workItemActorForAPITest(world.http.t, world.admin)
	current := authzWorldResult(world.workItems.Record(world.ctx, adminActor, world.project.ID, record.ID)).require(world.http.t)
	if err := world.workItems.DeleteRecord(world.ctx, adminActor, world.project.ID, record.ID, current.WorkItemRevision); err != nil {
		world.http.t.Fatal(err)
	}
}

func (world authzWorkItemWorld) replaceHiddenNote(t *testing.T, recordID, note string) {
	t.Helper()
	tx := authzWorldResult(world.db.BeginTx(world.ctx, nil)).require(t)
	defer tx.Rollback()
	// Change only the private input in both backing representations. The
	// visible row, its revision, and its timestamps are the same in both worlds.
	updateRecord := authzWorldResult(tx.ExecContext(world.ctx,
		`UPDATE records SET attributes=jsonb_set(attributes,'{notes-world}',to_jsonb($4::text))
		 WHERE (tenant_id,project_id,id)=($1,$2,$3)`, world.admin.TenantID, world.project.ID, recordID, note)).require(t)
	updateIndex := authzWorldResult(tx.ExecContext(world.ctx,
		`UPDATE search_documents SET content=$4
		 WHERE (tenant_id,project_id,object_id)=($1,$2,$3) AND object_kind='work_item'
		   AND fragment_kind='description' AND fragment_id='notes-world'`, world.admin.TenantID, world.project.ID, recordID, note)).require(t)
	for _, update := range []sql.Result{updateRecord, updateIndex} {
		if count := authzWorldResult(update.RowsAffected()).require(t); count != 1 {
			t.Fatalf("private fixture updated %d rows, expected one", count)
		}
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

func authzWorldFetch(h configurationHTTP, method, auth string, build func(string) (string, any)) testworld.Fetch {
	return func(cursor string) (testworld.Response, error) {
		path, input := build(cursor)
		var body io.Reader
		if input != nil {
			raw, err := json.Marshal(input)
			if err != nil {
				return testworld.Response{}, err
			}
			body = bytes.NewReader(raw)
		}
		request, err := http.NewRequestWithContext(h.ctx, method, h.server.URL+path, body)
		if err != nil {
			return testworld.Response{}, err
		}
		request.Header.Set("Authorization", auth)
		if input != nil {
			request.Header.Set("Content-Type", "application/json")
		}
		response, err := h.server.Client().Do(request)
		if err != nil {
			return testworld.Response{}, err
		}
		defer response.Body.Close()
		const maxResponse = 4 << 20
		raw, err := io.ReadAll(io.LimitReader(response.Body, maxResponse+1))
		if err != nil {
			return testworld.Response{}, err
		}
		if len(raw) > maxResponse {
			return testworld.Response{}, fmt.Errorf("test response exceeds %d bytes", maxResponse)
		}
		result := testworld.Response{Status: response.StatusCode, ContentType: response.Header.Get("Content-Type"), Body: raw}
		if strings.HasPrefix(result.ContentType, "text/csv") {
			result.Headers = map[string]string{}
			for _, key := range []string{"Content-Disposition", "X-Exported-Records", "Cache-Control", "X-Content-Type-Options"} {
				result.Headers[key] = response.Header.Get(key)
			}
		}
		return result, nil
	}
}

func (world authzWorkItemWorld) query(method, auth, cursorField string, build func(string) (string, any)) testworld.Query {
	return testworld.Query{Fetch: authzWorldFetch(world.http, method, auth, build), Pagination: testworld.Pagination{CursorField: cursorField}}
}

func (world authzWorkItemWorld) get(auth, path string) testworld.Query {
	return world.query(http.MethodGet, auth, "", func(string) (string, any) { return path, nil })
}

func captureAuthzWorld(t *testing.T, name string, query testworld.Query, status, wantPages int) []testworld.Response {
	t.Helper()
	pages, err := testworld.Capture(query)
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if wantPages > 0 && len(pages) != wantPages {
		t.Fatalf("%s: got %d pages, want %d, first response %s", name, len(pages), wantPages, pages[0].Body)
	}
	for i, page := range pages {
		if page.Status != status {
			t.Fatalf("%s page %d: got HTTP %d, want %d, response %s", name, i+1, page.Status, status, page.Body)
		}
	}
	return pages
}

func TestAuthorizationWorkItemHTTPNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	projectPath := "/open/v1/projects/" + world.project.ID
	first := world.ticket("共同前缀 alpha", "private-before", "2", false)
	world.ticket("共同前缀 omega", "", "3", false)
	world.delete(world.ticket("已删除的可见条目 1", "", "1", false))
	world.delete(world.ticket("已删除的可见条目 2", "", "1", false))
	panorama := authzWorldResult(newViewsTestService(world.db).CreatePanoramaView(world.ctx, viewsActorForAPITest(t, world.admin), viewsmodel.PanoramaViewInput{
		Name: "授权观察全景", SpaceID: world.project.SpaceID, Visibility: "shared",
		Sources: []viewsmodel.PanoramaViewSource{{ProjectID: world.project.ID, TypeID: "ticket-world"}},
	})).require(t)
	panoramaPath := "/open/v1/panorama-views/" + panorama.ID
	world.http.request(http.MethodPost, "/open/v1/me/recent-items", world.reader,
		searchbiz.RecentSearchItemRef{Kind: "work_item", ProjectID: world.project.ID, ID: first.ID}, http.StatusNoContent)
	recordList := func(auth string) testworld.Query {
		return world.query(http.MethodPost, auth, "nextCursor", func(cursor string) (string, any) {
			return projectPath + "/records:query", workitemquery.RecordQueryInput{FieldIDs: &[]string{"notes-world", "state-world"}, Limit: 1, Cursor: cursor, Sort: "title_asc"}
		})
	}
	search := func(text string, match []string) testworld.Query {
		return world.query(http.MethodPost, world.reader, "groups.0.nextCursor", func(cursor string) (string, any) {
			input := searchquery.GlobalSearchInput{Query: text, Categories: []string{querysearch.SearchWorkItems}, ProjectIDs: []string{world.project.ID}, MatchScopes: match, Limit: 1}
			if cursor != "" {
				input.Cursors = map[string]string{querysearch.SearchWorkItems: cursor}
			}
			return "/open/v1/search", input
		})
	}
	cases := []struct {
		name      string
		query     testworld.Query
		pageCount int
	}{
		{"record detail", world.get(world.reader, projectPath+"/records/"+first.ID), 1},
		{"field form and options", world.get(world.reader, projectPath+"/records/"+first.ID+"/detail-form"), 1},
		{"record schema", world.get(world.reader, projectPath+"/record-schema"), 1},
		{"record list pagination", recordList(world.reader), 2},
		{"record csv export", world.query(http.MethodPost, world.reader, "", func(string) (string, any) {
			return projectPath + "/records:export", workitemquery.RecordExportInput{Columns: []string{"__id", "__title", "notes-world"}}
		}), 1},
		{"record recycle bin pagination", world.query(http.MethodGet, world.reader, "nextCursor", func(cursor string) (string, any) {
			query := url.Values{"limit": {"1"}}
			if cursor != "" {
				query.Set("cursor", cursor)
			}
			return projectPath + "/record-recycle-bin?" + query.Encode(), nil
		}), 2},
		{"panorama records pagination", world.query(http.MethodPost, world.reader, "nextCursor", func(cursor string) (string, any) {
			return panoramaPath + "/records:query", panoramaquery.ViewQueryInput{Limit: 1, Cursor: cursor}
		}), 2},
		{"title search totals ranking and pagination", search("共同前缀", []string{"title"}), 2},
		{"hidden description cannot match", search("private-after", []string{"description"}), 1},
		{"search title suggestions", world.get(world.reader, "/open/v1/search:suggest?q="+url.QueryEscape("共同前缀")), 1},
		{"recent work items", world.get(world.reader, "/open/v1/me/recent-items"), 1},
		{"empty suggestions recent work items", world.get(world.reader, "/open/v1/search:suggest?q="), 1},
	}
	before := make([][]testworld.Response, len(cases))
	for i, test := range cases {
		before[i] = captureAuthzWorld(t, test.name, test.query, http.StatusOK, test.pageCount)
	}
	ownerQuery := recordList(world.owner)
	unfiltered := captureAuthzWorld(t, "control without the reader row filter", ownerQuery, http.StatusOK, 2)
	if strings.Contains(string(before[0][0].Body), "private-before") || strings.Contains(string(before[1][0].Body), "notes-world") ||
		before[4][0].Headers["X-Exported-Records"] != "2" {
		t.Fatal("the baseline did not include the visible rows or exposed the private field")
	}

	world.replaceHiddenNote(t, first.ID, "private-after")
	hidden := world.ticket("共同前缀 beta", "", "1", true)
	world.delete(world.ticket("已删除的私密条目", "", "1", true))
	authzWorldResult(world.db.ExecContext(world.ctx, `INSERT INTO search_recent_items
		(tenant_id,member_id,project_id,object_kind,object_id,accessed_at)
		VALUES ($1,$2,$3,'work_item',$4,'2030-01-01T00:00:00Z')`, world.editor.TenantID, world.editor.MemberID, world.project.ID, hidden.ID)).require(t)

	for i, test := range cases {
		t.Run(test.name, func(t *testing.T) {
			after := captureAuthzWorld(t, test.name, test.query, http.StatusOK, test.pageCount)
			if err := testworld.Equal(before[i], after); err != nil {
				t.Fatal(err)
			}
		})
	}
	t.Run("undiscoverable direct lookup", func(t *testing.T) {
		const missing = "018fa000-0000-7000-8000-0000000000ee"
		missingPage := captureAuthzWorld(t, "absent record", world.get(world.reader, projectPath+"/records/"+missing), http.StatusNotFound, 1)
		hiddenPage := captureAuthzWorld(t, "private record", world.get(world.reader, projectPath+"/records/"+hidden.ID), http.StatusNotFound, 1)
		if err := testworld.Equal(missingPage, hiddenPage); err != nil {
			t.Fatal(err)
		}
	})
	t.Run("negative control without reader row filter", func(t *testing.T) {
		after := captureAuthzWorld(t, "control without the reader row filter", ownerQuery, http.StatusOK, 3)
		if err := testworld.Equal(unfiltered, after); err == nil {
			t.Fatal("the harness did not detect the extra row when run without the reader restriction")
		}
	})
}

func TestAuthorizationPlanDraftHTTPReadOnlyNoninterferenceOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	root := world.ticket("可读取的计划", "", "1", false)
	path := "/open/v1/projects/" + world.project.ID + "/records/" + root.ID + "/plan/draft"
	readerQuery := world.get(world.readOnly, path)
	before := captureAuthzWorld(t, "read-only draft before hidden change", readerQuery, http.StatusOK, 1)

	task := authzWorldResult(createAPITestRecord(world.http.t, world.workItems, world.ctx, world.admin, world.project.ID, workitemmodel.CreateWorkItemInput{
		TypeID: "private-plan-task", Title: "不可读的隐藏计划行", OwnerID: root.ID,
	}, "")).require(t)
	ownerDraft := configurationHTTPDecode[planningbiz.RecordPlanDraft](world.http, http.MethodGet, path, world.owner, nil, http.StatusOK)
	dates := planningbiz.RecordPlanDraftDates{StartDate: "2026-02-02", DueDate: "2026-02-03"}
	written := configurationHTTPDecode[planningbiz.RecordPlanDraft](world.http, http.MethodPatch, path, world.owner,
		planningbiz.SaveRecordPlanDraftInput{Revision: ownerDraft.Revision, Changes: []planningbiz.RecordPlanDraftEdit{{RowID: "record:" + task.ID, Dates: &dates}}}, http.StatusOK)
	if written.Revision == ownerDraft.Revision || len(written.Changes) != 1 {
		t.Fatal("the draft fixture did not record the hidden edit")
	}
	after := captureAuthzWorld(t, "read-only draft after hidden change", readerQuery, http.StatusOK, 1)
	if err := testworld.Equal(before, after); err != nil {
		t.Fatal(err)
	}
}
