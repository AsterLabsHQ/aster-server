package server_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	viewsmodel "github.com/AsterLabsHQ/aster-server/internal/biz/views/model"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	insightsproviders "github.com/AsterLabsHQ/aster-server/internal/data/assembly/insights"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
)

func TestSavedPanoramaViewHTTP200ProjectsOnPostgres(t *testing.T) {
	const (
		sourceCount = 200
		routeLimit  = 10 * time.Second
		typeID      = "ticket-panorama"
		stateField  = "state-panorama"
		rankField   = "rank-panorama"
		rankColumn  = "release-order"
		viewsPath   = "/open/v1/panorama-views"
	)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	db := workItemConfigurationHTTPDB(t, ctx)
	identity := newIdentityTestService(db)
	tenant, err := identity.CreateTenant(ctx, identitydata.CreateTenantInput{
		Slug: "panorama-scope", Name: "全景视图容量验收", OwnerLogin: "panorama-owner", OwnerName: "视图管理员",
	})
	if err != nil {
		t.Fatal(err)
	}
	owner := testworld.Actor{TenantID: tenant.TenantID, MemberID: tenant.MemberID}
	member, err := identity.CreateTenantMember(ctx, identityTestSubject(t, owner), owner.RequestID, identitybiz.CreateTenantMemberInput{
		Kind: "human", Name: "发布协调员", Login: "panorama-coordinator",
	})
	if err != nil {
		t.Fatal(err)
	}
	auth := func(memberID string) string {
		t.Helper()
		actor := testworld.Actor{TenantID: owner.TenantID, MemberID: memberID}
		token, err := identity.IssueMemberAccessToken(ctx, identityTestSubject(t, actor), memberID, identitybiz.IssueMemberAccessTokenInput{Name: "saved Panorama acceptance"})
		if err != nil {
			t.Fatal(err)
		}
		return "Bearer " + token.Token
	}
	adminAuth, editorAuth := auth(owner.MemberID), auth(member.ID)
	definitions := newDefinitionTestService(db, identity)
	ownerActor := definitionActorForAPITest(t, owner)
	home, err := definitions.CreateSpace(ctx, ownerActor, "发布协调空间")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := definitions.SetSpaceMember(ctx, ownerActor, home.ID, member.ID, "admin"); err != nil {
		t.Fatal(err)
	}
	delivery, err := definitions.CreateSpace(ctx, ownerActor, "交付项目空间")
	if err != nil {
		t.Fatal(err)
	}
	definition := workItemDeliveryDefinition("panorama", "发布检查", "选择本项目的交付状态。")

	type expectedRecord struct {
		projectID string
		recordID  string
		rank      string
	}
	sources := make([]viewsmodel.PanoramaViewSource, 0, sourceCount+1)
	mappings := make([]viewsmodel.PanoramaViewColumnMapping, 0, sourceCount+1)
	expected := make([]expectedRecord, 0, sourceCount*2)
	filter := &viewsmodel.RecordQueryFilter{FieldID: stateField, Operator: "eq", Value: json.RawMessage(`"done-panorama"`)}
	seedRecord := func(projectID, rank, state string) workitemmodel.Record {
		t.Helper()
		record, err := createAPITestRecord(t, newWorkItemTestService(db), ctx, owner, projectID, workitemmodel.CreateWorkItemInput{
			TypeID: typeID, Title: "容量发布 " + rank, Values: map[string]json.RawMessage{
				stateField: json.RawMessage(`"` + state + `"`), rankField: json.RawMessage(rank),
			},
		}, "")
		if err != nil {
			t.Fatal(err)
		}
		return record
	}
	for i := range sourceCount + 1 {
		project, err := createDefinedProject(ctx, definitions, ownerActor, configmodel.CreateProjectInput{
			Name: fmt.Sprintf("发布项目 %03d", i+1), SpaceID: delivery.ID,
		}, definition)
		if err != nil {
			t.Fatalf("create project %d: %v", i+1, err)
		}
		sources = append(sources, viewsmodel.PanoramaViewSource{ProjectID: project.ID, TypeID: typeID, Filter: filter})
		mappings = append(mappings, viewsmodel.PanoramaViewColumnMapping{ProjectID: project.ID, TypeID: typeID, FieldID: rankField})
		if i == sourceCount {
			seedRecord(project.ID, "0", "done-panorama")
			continue
		}
		if _, err := newDefinitionTestService(db, identity).SetProjectMember(ctx, definitionActorForAPITest(t, owner), project.ID, member.ID, "viewer"); err != nil {
			t.Fatalf("grant source project %d: %v", i+1, err)
		}
		for offset := range 2 {
			rank := strconv.Itoa(i*2 + offset + 1)
			record := seedRecord(project.ID, rank, "done-panorama")
			expected = append(expected, expectedRecord{project.ID, record.ID, rank})
		}
		if i == 0 || i == sourceCount-1 {
			seedRecord(project.ID, "-1", "later-panorama")
		}
	}
	handler := kratoshttp.NewServer(kratoshttp.Timeout(routeLimit))
	if err := api.Register(handler, tenantHTTPConfig(db, api.Config{Identity: identity, Definition: newDefinitionTestService(db, identity), ViewsWrite: newViewsTestService(db), Panorama: insightsproviders.NewPanoramaReader(db), Metrics: insightsproviders.NewMetricsReader(db)}, identity)); err != nil {
		t.Fatal(err)
	}
	server := orgHTTPTestServer(t, handler, identity, tenant.TenantID)
	defer server.Close()
	server.Client().Timeout = routeLimit
	h := configurationHTTP{t, ctx, server}
	input := viewsmodel.PanoramaViewInput{
		Name: "发布全景 200 个来源", SpaceID: home.ID, Visibility: "shared", Scope: "condition", Sort: "created_desc",
		Sources:           sources[:sourceCount],
		Columns:           []viewsmodel.PanoramaViewColumn{{ID: rankColumn, Name: "发布顺序", Mappings: mappings[:sourceCount]}},
		DefaultOperations: &viewsmodel.PanoramaViewOperations{SortColumnID: rankColumn, SortDirection: "asc"},
	}
	overSources := input
	overSources.Sources, overSources.Columns, overSources.DefaultOperations = sources, nil, nil
	h.expectProblem(http.MethodPost, viewsPath, adminAuth, overSources, http.StatusBadRequest, "invalid_json")
	overMappings := input
	overMappings.Columns = []viewsmodel.PanoramaViewColumn{{ID: rankColumn, Name: "发布顺序", Mappings: mappings}}
	h.expectProblem(http.MethodPost, viewsPath, adminAuth, overMappings, http.StatusBadRequest, "invalid_json")
	start := time.Now()
	view := configurationHTTPDecode[viewsmodel.PanoramaView](h, http.MethodPost, viewsPath, adminAuth, input, http.StatusCreated)
	t.Logf("saved Panorama creation across %d sources: %v", sourceCount, time.Since(start))
	viewPath := viewsPath + "/" + view.ID
	queryPath := viewPath + "/records:query"
	checkDefinition := func(action string, definition viewsmodel.PanoramaView, count int, direction string) {
		t.Helper()
		if definition.ID != view.ID || !definition.CanEdit || len(definition.Sources) != count ||
			len(definition.Columns) != 1 || len(definition.Columns[0].Mappings) != count ||
			definition.DefaultOperations == nil || definition.DefaultOperations.SortDirection != direction {
			t.Fatalf("%s returned the wrong saved definition scope: sources=%d columns=%d defaults=%+v",
				action, len(definition.Sources), len(definition.Columns), definition.DefaultOperations)
		}
		seen := make(map[string]bool, count)
		for _, source := range definition.Sources {
			if seen[source.ProjectID] || source.TypeID != typeID || source.Filter == nil || source.Filter.FieldID != stateField {
				t.Fatalf("%s returned a duplicate or malformed source: %+v", action, source)
			}
			seen[source.ProjectID] = true
		}
		mapped := make(map[string]bool, count)
		for _, mapping := range definition.Columns[0].Mappings {
			if !seen[mapping.ProjectID] || mapped[mapping.ProjectID] || mapping.TypeID != typeID || mapping.FieldID != rankField {
				t.Fatalf("%s returned an unexpected mapping: %+v", action, mapping)
			}
			mapped[mapping.ProjectID] = true
		}
	}
	checkDefinition("create", view, sourceCount, "asc")
	start = time.Now()
	reloaded := configurationHTTPDecode[viewsmodel.PanoramaView](h, http.MethodGet, viewPath, editorAuth, nil, http.StatusOK)
	t.Logf("saved Panorama detail across %d sources: %v", sourceCount, time.Since(start))
	checkDefinition("reload", reloaded, sourceCount, "asc")
	if !viewsmodel.ValidPanoramaSettingsRevision(view.Revision) || !viewsmodel.ValidPanoramaSettingsRevision(reloaded.Revision) || reloaded.Columns[0].OperationsKind != "number" {
		t.Fatalf("unexpected initial saved view revisions %q and %q or column kind %q",
			view.Revision, reloaded.Revision, reloaded.Columns[0].OperationsKind)
	}

	baseQuery := panoramaquery.ViewQueryInput{Search: "容量发布", Limit: 100}
	read := func(step string, ordered []expectedRecord, pages int) (panoramaquery.ViewQueryInput, panoramaquery.ReadRevision) {
		t.Helper()
		query, continuation := baseQuery, baseQuery
		var revision panoramaquery.ReadRevision
		for pageIndex := range pages {
			begin := pageIndex * baseQuery.Limit
			end := min(begin+baseQuery.Limit, len(ordered))
			start := time.Now()
			page := configurationHTTPDecode[panoramaquery.ViewPage](h, http.MethodPost, queryPath, editorAuth, query, http.StatusOK)
			t.Logf("saved Panorama %s page %d (%d rows): %v", step, pageIndex+1, len(page.Items), time.Since(start))
			if pageIndex == 0 {
				revision = page.ViewRevision
			}
			if revision == "" || page.ViewRevision != revision || len(page.Items) != end-begin || (page.NextCursor != "") != (end < len(ordered)) {
				t.Fatalf("%s page %d has wrong revision, count or continuation: viewRevision=%q items=%d continuation=%t",
					step, pageIndex+1, page.ViewRevision, len(page.Items), page.NextCursor != "")
			}
			for offset, want := range ordered[begin:end] {
				got := page.Items[offset]
				if got.Project.ID != want.projectID || got.Record.ID != want.recordID || got.Record.TypeID != typeID ||
					got.Record.CanEdit || got.DisplayValues[rankColumn] != want.rank || got.StatusName != "待处理" {
					t.Fatalf("%s returned incorrect ordered/projected row %d: %+v", step, begin+offset+1, got)
				}
			}
			query.Cursor = page.NextCursor
			if pageIndex == 0 {
				continuation.Cursor = page.NextCursor
			}
		}
		return continuation, revision
	}
	originalCursor, originalReadRevision := read("ascending", expected, 4)
	name := "发布全景降序"
	edit := viewsmodel.PanoramaViewEditInput{Revision: view.Revision, Name: &name,
		DefaultOperations: &viewsmodel.PanoramaViewOperations{SortColumnID: rankColumn, SortDirection: "desc"}}
	initialEditorRevision := reloaded.Revision
	start = time.Now()
	updated := configurationHTTPDecode[viewsmodel.PanoramaView](h, http.MethodPut, viewPath, adminAuth, edit, http.StatusOK)
	t.Logf("saved Panorama update across %d sources: %v", sourceCount, time.Since(start))
	reloaded = configurationHTTPDecode[viewsmodel.PanoramaView](h, http.MethodGet, viewPath, editorAuth, nil, http.StatusOK)
	checkDefinition("updated reload", reloaded, sourceCount, "desc")
	if updated.Revision == view.Revision || reloaded.Revision == initialEditorRevision || reloaded.Name != name {
		t.Fatalf("saved update was not durably reloaded at its new revision: update=%q reload=%q name=%q", updated.Revision, reloaded.Revision, reloaded.Name)
	}
	h.expectProblem(http.MethodPost, queryPath, editorAuth, originalCursor, http.StatusConflict, "stale_query_cursor")
	slices.Reverse(expected)
	preRevoke, updatedReadRevision := read("descending", expected, 1)
	if updatedReadRevision == originalReadRevision {
		t.Fatal("changing visible settings did not change the records query version")
	}
	revoked := sources[sourceCount-1].ProjectID
	h.request(http.MethodDelete, "/open/v1/projects/"+revoked+"/members/"+member.ID, adminAuth, nil, http.StatusNoContent)
	h.expectProblem(http.MethodPost, queryPath, editorAuth, preRevoke, http.StatusConflict, "stale_query_cursor")
	lost := configurationHTTPDecode[viewsmodel.PanoramaView](h, http.MethodGet, viewPath, editorAuth, nil, http.StatusOK)
	checkDefinition("after source authorization loss", lost, sourceCount-1, "desc")
	if lost.Revision == reloaded.Revision || slices.ContainsFunc(lost.Sources, func(source viewsmodel.PanoramaViewSource) bool {
		return source.ProjectID == revoked
	}) {
		t.Fatalf("source authorization loss did not project the reduced settings: revision=%q", lost.Revision)
	}
	full := configurationHTTPDecode[viewsmodel.PanoramaView](h, http.MethodGet, viewPath, adminAuth, nil, http.StatusOK)
	checkDefinition("owner after reader authorization loss", full, sourceCount, "desc")
	if full.Revision != updated.Revision {
		t.Fatal("changing another actor's source grant changed the owner's settings")
	}
	_, afterRevokeReadRevision := read("after revocation", expected[2:], 4)
	if afterRevokeReadRevision == updatedReadRevision {
		t.Fatal("visible source revocation did not change the records query version")
	}
}
