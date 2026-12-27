package server_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	openplatformbiz "github.com/AsterLabsHQ/aster-server/internal/biz/openplatform"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld"
	"github.com/AsterLabsHQ/aster-server/test/testworld/datafixture"
)

func TestCrossProjectRecordQueryHTTP200ProjectsOnPostgres(t *testing.T) {
	const (
		projectCount = 200
		routeTimeout = 10 * time.Second
		queryPath    = "/open/v1/records:query"
		typeID       = "ticket-scale"
		rankFieldID  = "rank-scale"
		sharedRank   = "release-order"
	)
	ctx, cancel := context.WithTimeout(t.Context(), 3*time.Minute)
	defer cancel()
	db := workItemConfigurationHTTPDB(t, ctx)
	identity := newIdentityTestService(db)
	platform := newOpenPlatformTestService(db)
	tenant, err := identity.CreateTenant(ctx, identitydata.CreateTenantInput{
		Slug: "record-query-scale", Name: "查询容量验收", OwnerLogin: "scale-admin", OwnerName: "配置管理员",
	})
	if err != nil {
		t.Fatal(err)
	}
	admin := testworld.Actor{TenantID: tenant.TenantID, MemberID: tenant.MemberID}
	member, err := identity.CreateTenantMember(ctx, identityTestSubject(t, admin), admin.RequestID, identitybiz.CreateTenantMemberInput{
		Kind: "human", Name: "项目查询成员", Login: "scale-reader",
	})
	if err != nil {
		t.Fatal(err)
	}
	memberActor := testworld.Actor{TenantID: admin.TenantID, MemberID: member.ID}
	memberToken, err := identity.IssueMemberAccessToken(ctx, identityTestSubject(t, memberActor), member.ID, identitybiz.IssueMemberAccessTokenInput{Name: "HTTP scale acceptance"})
	if err != nil {
		t.Fatal(err)
	}
	memberAuth := "Bearer " + memberToken.Token

	definitions := newDefinitionTestService(db, identity)
	adminActor := definitionActorForAPITest(t, admin)
	space, err := definitions.CreateSpace(ctx, adminActor, "多项目发布管理")
	if err != nil {
		t.Fatal(err)
	}
	definition := workItemDeliveryDefinition("scale", "交付事项", "选择交付状态。")
	scopes := []string{openplatformbiz.ApplicationScopeWorkItemsRead}
	subject := openPlatformTestSubject(t, admin)
	app, err := platform.CreateApplication(ctx, subject, "cross-project-scale-http-test", openplatformbiz.CreateApplicationInput{Name: "项目查询应用", Visibility: "private", Scopes: scopes})
	if err != nil {
		t.Fatal(err)
	}
	installation, err := platform.InstallApplication(ctx, subject, "cross-project-scale-http-test", openplatformbiz.InstallApplicationInput{ApplicationID: app.ID, Scopes: scopes})
	if err != nil {
		t.Fatal(err)
	}

	projects := make([]workitemquery.CrossRecordProjectQuery, 0, projectCount+1)
	records := make([]string, 0, projectCount)
	for i := range projectCount + 1 {
		project, err := createDefinedProject(ctx, definitions, adminActor, configmodel.CreateProjectInput{
			Name: fmt.Sprintf("交付项目 %03d", i+1), SpaceID: space.ID,
		}, definition)
		if err != nil {
			t.Fatalf("create project %d: %v", i+1, err)
		}
		rank := i + 1
		if i == projectCount {
			rank = 0
		}
		item, err := createAPITestRecord(t, newWorkItemTestService(db), ctx, admin, project.ID, workitemmodel.CreateWorkItemInput{
			TypeID: typeID, Title: fmt.Sprintf("发布容量验收 %03d", rank), Values: map[string]json.RawMessage{
				"state-scale": json.RawMessage(`"done-scale"`), rankFieldID: json.RawMessage(strconv.Itoa(rank)),
			},
		}, "")
		if err != nil {
			t.Fatalf("create work item for project %d: %v", i+1, err)
		}
		projects = append(projects, workitemquery.CrossRecordProjectQuery{ProjectID: project.ID,
			Query:         workitemquery.RecordQueryInput{TypeIDs: []string{typeID}, FieldIDs: &[]string{rankFieldID}},
			FieldMappings: []workitemquery.CrossProjectRecordFieldMapping{{FieldKey: sharedRank, ProjectFieldKey: "priority-scale"}},
		})
		if i == projectCount {
			continue
		}
		records = append(records, item.ID)
		if _, err := newDefinitionTestService(db, identity).SetProjectMember(ctx, definitionActorForAPITest(t, admin), project.ID, member.ID, "viewer"); err != nil {
			t.Fatalf("grant member project %d: %v", i+1, err)
		}
		if _, err := platform.PutApplicationProjectGrant(ctx, subject, "cross-project-scale-http-test", installation.Installation.ID, project.ID, openplatformbiz.SetApplicationProjectGrantInput{Role: "viewer", AutomationAssign: false}); err != nil {
			t.Fatalf("grant OAuth application project %d: %v", i+1, err)
		}
	}

	handler := kratoshttp.NewServer(kratoshttp.Timeout(routeTimeout))
	if err := api.Register(handler, tenantHTTPConfig(db, api.Config{
		Identity: identity, Definition: newDefinitionTestService(db, identity),
		OpenPlatform:  platform,
		WorkItemQuery: datafixture.NewWorkItemQueryReader(db),
	}, identity)); err != nil {
		t.Fatal(err)
	}
	server := orgHTTPTestServer(t, handler, identity, tenant.TenantID)
	defer server.Close()
	server.Client().Timeout = routeTimeout
	h := configurationHTTP{t, ctx, server}
	basicAuth := "Basic " + base64.StdEncoding.EncodeToString([]byte(installation.ClientID+":"+installation.ClientSecret))
	applicationToken := configurationHTTPDecode[openplatformbiz.ApplicationAccessToken](h, http.MethodPost, "/oauth/token", basicAuth,
		url.Values{"grant_type": {"client_credentials"}, "scope": {openplatformbiz.ApplicationScopeWorkItemsRead}}, http.StatusOK)
	appAuth := "Bearer " + applicationToken.AccessToken

	query := workitemquery.CrossProjectRecordQueryInput{
		Projects: projects[:projectCount], Limit: 100,
		Shared: &workitemquery.CrossProjectRecordSharedCriteria{
			Search: "发布容量验收",
			Filter: &workitemquery.PortableFilter{FieldKey: sharedRank, FieldKind: "number", Operator: "gte", Value: json.RawMessage(`0`)},
		},
		Sort: &workitemquery.CrossProjectRecordSort{FieldKey: sharedRank, FieldKind: "number", Direction: "asc"},
	}
	tooMany := query
	tooMany.Projects = projects
	h.expectProblem(http.MethodPost, queryPath, memberAuth, tooMany, http.StatusBadRequest, "invalid_json")

	read := func(identity, auth string) workitemquery.CrossProjectRecordQueryInput {
		t.Helper()
		input := query
		continuation := query
		for pageIndex := range 2 {
			start := time.Now()
			page := configurationHTTPDecode[workitemquery.CrossProjectRecordQueryPage](h, http.MethodPost, queryPath, auth, input, http.StatusOK)
			t.Logf("%s query across %d projects, page %d: %v", identity, projectCount, pageIndex+1, time.Since(start))
			if len(page.Items) != query.Limit || (page.NextCursor != "") != (pageIndex == 0) ||
				len(page.ProjectRevisions) != projectCount {
				t.Fatalf("%s page %d has %d items, %d project revisions, continuation %v", identity, pageIndex+1,
					len(page.Items), len(page.ProjectRevisions), page.NextCursor != "")
			}
			revisions := make(map[string]int64, projectCount)
			for _, revision := range page.ProjectRevisions {
				revisions[revision.ProjectID] = revision.ConfigRevision
			}
			for _, project := range query.Projects {
				if revisions[project.ProjectID] < 1 {
					t.Fatalf("%s page %d has no revision for selected project %s", identity, pageIndex+1, project.ProjectID)
				}
			}
			for offset, item := range page.Items {
				i := pageIndex*query.Limit + offset
				if item.ID != records[i] || item.ProjectID != query.Projects[i].ProjectID || item.TypeID != typeID || item.CanEdit || !item.WorkItemRevision.Valid() ||
					len(item.Values) != 1 || string(item.Values[rankFieldID]) != strconv.Itoa(i+1) {
					t.Fatalf("%s row %d did not match its expected project, rank, projection or permissions: %+v", identity, i+1, item)
				}
			}
			input.Cursor = page.NextCursor
			if pageIndex == 0 {
				continuation.Cursor = page.NextCursor
			}
		}
		return continuation
	}
	memberContinuation := read("member", memberAuth)
	appContinuation := read("OAuth application", appAuth)

	lastProjectID := query.Projects[projectCount-1].ProjectID
	if err := newDefinitionTestService(db, identity).RemoveProjectMember(ctx, definitionActorForAPITest(t, admin), lastProjectID, member.ID); err != nil {
		t.Fatal(err)
	}
	if err := platform.RemoveApplicationProjectGrant(ctx, subject, "cross-project-scale-http-test", installation.Installation.ID, lastProjectID); err != nil {
		t.Fatal(err)
	}
	for _, identity := range []struct {
		auth         string
		continuation workitemquery.CrossProjectRecordQueryInput
	}{{memberAuth, memberContinuation}, {appAuth, appContinuation}} {
		h.expectProblem(http.MethodPost, queryPath, identity.auth, query, http.StatusNotFound, "project_not_found")
		h.expectProblem(http.MethodPost, queryPath, identity.auth, identity.continuation, http.StatusNotFound, "project_not_found")
	}
}
