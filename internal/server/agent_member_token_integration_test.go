package server_test

import (
	"net/http"
	"testing"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	searchquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/search"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	identitydata "github.com/AsterLabsHQ/aster-server/internal/data/identity"
	querysearch "github.com/AsterLabsHQ/aster-server/internal/data/query/search"
)

func TestAgentMemberTokenReadOnlyOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	admin := identityTestSubject(t, world.admin)
	agent := authzWorldResult(world.identity.CreateTenantMember(world.ctx, admin, "create-agent", identitybiz.CreateTenantMemberInput{
		Kind: identitydata.MemberKindAgent, Name: "Project agent",
	})).require(t)
	issued := authzWorldResult(world.identity.IssueMemberAccessToken(world.ctx, admin, agent.ID, identitybiz.IssueMemberAccessTokenInput{
		Name: "Agent integration",
	})).require(t)
	token := "Bearer " + issued.Token

	// Match the space and project roles of the human editor using world.reader.
	authzWorldResult(world.definitions.SetSpaceMember(world.ctx, world.adminActor, world.project.SpaceID, agent.ID, "member")).require(t)
	authzWorldResult(world.definitions.SetProjectMember(world.ctx, world.adminActor, world.project.ID, agent.ID, "editor")).require(t)
	const phrase = "Agent visibility"
	record := world.ticket(phrase+" public", "restricted field", "1", false)
	hidden := world.ticket(phrase+" private", "", "2", true)
	records := "/open/v1/projects/" + world.project.ID + "/records"
	path := records + "/" + record.ID
	view := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodGet, path, token, nil, http.StatusOK)
	if view.ID != record.ID || !view.Revision.Valid() {
		t.Fatal("agent could not read the visible record and its scoped revision")
	}
	if _, exposed := view.Values["notes-world"]; exposed {
		t.Fatal("agent received a restricted field")
	}
	world.http.expectProblem(http.MethodGet, records+"/"+hidden.ID, token, nil, http.StatusNotFound, "record_not_found")
	search := configurationHTTPDecode[searchquery.GlobalSearchResult](world.http, http.MethodPost, "/open/v1/search", token,
		searchquery.GlobalSearchInput{Query: phrase, ProjectIDs: []string{world.project.ID}, Categories: []string{querysearch.SearchWorkItems}}, http.StatusOK)
	if len(search.Groups) != 1 || len(search.Groups[0].Items) != 1 || search.Groups[0].Items[0].ID != record.ID {
		t.Fatal("agent search did not return exactly the visible record")
	}

	other := authzWorldResult(world.identity.CreateTenant(world.ctx, identitydata.CreateTenantInput{
		Slug: "other-agent-host", Name: "Other organization", OwnerLogin: "other-owner", OwnerName: "Other owner",
	})).require(t)
	request, err := http.NewRequestWithContext(world.ctx, http.MethodGet, world.http.server.URL+path, nil)
	must(t, err)
	request.Host, err = orgHostForFixture(world.ctx, world.identity, other.TenantID)
	must(t, err)
	request.Header.Set("Authorization", token)
	response, err := world.http.server.Client().Do(request)
	must(t, err)
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatalf("agent token on another organization host returned HTTP %d", response.StatusCode)
	}

	const denial = "agent_token_read_only"
	comment := workitembiz.CreateRecordCommentInput{Body: "Review requested"}
	world.http.expectProblem(http.MethodPost, path+"/comments", token, comment, http.StatusForbidden, denial)
	world.http.expectProblem(http.MethodPatch, path, token, map[string]any{
		"revision": view.Revision, "title": "Changed by agent",
	}, http.StatusForbidden, denial)

	// Bypass HTTP and use the same authenticated member in both the shared
	// and exclusive project write paths. Neither may trust the editor role alone.
	subject, err := world.identity.ResolveMemberAccessToken(world.ctx, world.admin.TenantID, issued.Token)
	must(t, err)
	actor := workitemmodel.Actor{Subject: subject, RequestID: "direct-agent-command"}
	_, err = world.workItems.CreateRecordComment(world.ctx, actor, world.project.ID, record.ID, comment, "")
	if problem, ok := errs.As(err); !ok || problem.Code != denial {
		t.Fatalf("direct agent comment returned %v", err)
	}
	err = world.workItems.DeleteRecord(world.ctx, actor, world.project.ID, record.ID, view.Revision)
	if problem, ok := errs.As(err); !ok || problem.Code != denial {
		t.Fatalf("direct agent delete returned %v", err)
	}

	var title string
	var revision int64
	var comments, events int
	must(t, world.db.QueryRowContext(world.ctx, `SELECT title, revision,
		(SELECT count(*) FROM record_comments WHERE (tenant_id,project_id,record_id)=($1,$2,$3)),
		(SELECT count(*) FROM audit_events WHERE (tenant_id,project_id,actor_member_id)=($1,$2,$4))
		FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		world.admin.TenantID, world.project.ID, record.ID, agent.ID).Scan(&title, &revision, &comments, &events))
	if title != record.Title || revision != record.Revision || comments != 0 || events != 0 {
		t.Fatalf("denied writes changed data: title=%q revision=%d comments=%d events=%d", title, revision, comments, events)
	}

	human := configurationHTTPDecode[workitembiz.WorkItemSnapshot](world.http, http.MethodGet, path, world.reader, nil, http.StatusOK)
	world.http.request(http.MethodPatch, path, world.reader, map[string]any{
		"revision": human.Revision, "title": "Changed by human",
	}, http.StatusOK)
	world.http.request(http.MethodPost, path+"/comments", world.reader, comment, http.StatusCreated)

	// A human may add an agent as a participant. An admin role still does
	// not authorize the agent to change other members or role defaults.
	must(t, world.workItems.SetRecordFollower(world.ctx, workItemActorForAPITest(t, world.admin), world.project.ID, record.ID, agent.ID, true))
	authzWorldResult(world.definitions.SetProjectMember(world.ctx, world.adminActor, world.project.ID, agent.ID, "admin")).require(t)
	_, err = world.definitions.SetProjectMember(world.ctx, definitionbiz.Actor{Subject: subject, RequestID: "agent-admin"},
		world.project.ID, world.editor.MemberID, "viewer")
	if problem, ok := errs.As(err); !ok || problem.Code != denial {
		t.Fatalf("agent with admin role changed project membership or returned a different error: %v", err)
	}
	_, err = world.workItems.ReplaceProjectRoleDefaultBindings(world.ctx, actor, world.project.ID,
		workitemmodel.ReplaceProjectRoleDefaultBindingsInput{Bindings: []workitemmodel.ProjectRoleDefaultBinding{}})
	if problem, ok := errs.As(err); !ok || problem.Code != denial {
		t.Fatalf("agent with admin role changed role bindings or returned a different error: %v", err)
	}
}
