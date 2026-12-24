package server_test

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/agent"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

type credentialTransport struct {
	base        http.RoundTripper
	host, token string
}

func (c credentialTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Host = c.host
	r.Header.Set("Authorization", c.token)
	return c.base.RoundTrip(r)
}

type toolClient struct {
	t       *testing.T
	session *mcp.ClientSession
}

// The official client negotiates the protocol, as the assistants of people do.
func connectTools(t *testing.T, server *httptest.Server, host, path, token string) toolClient {
	t.Helper()
	client := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "1"}, nil)
	session, err := client.Connect(t.Context(), &mcp.StreamableClientTransport{
		Endpoint: server.URL + path, DisableStandaloneSSE: true,
		HTTPClient: &http.Client{Transport: credentialTransport{server.Client().Transport, host, token}},
	}, nil)
	must(t, err)
	t.Cleanup(func() { _ = session.Close() })
	return toolClient{t, session}
}

func (c toolClient) names() []string {
	c.t.Helper()
	list, err := c.session.ListTools(c.t.Context(), nil)
	must(c.t, err)
	names := make([]string, 0, len(list.Tools))
	for _, tool := range list.Tools {
		names = append(names, tool.Name)
	}
	slices.Sort(names)
	return names
}

// call returns the text of a refusal, or decodes the result.
func (c toolClient) call(name string, arguments, result any) string {
	c.t.Helper()
	got, err := c.session.CallTool(c.t.Context(), &mcp.CallToolParams{Name: name, Arguments: arguments})
	must(c.t, err)
	text := got.Content[0].(*mcp.TextContent).Text
	if got.IsError {
		return text
	}
	if result != nil {
		must(c.t, json.Unmarshal([]byte(text), result))
	}
	return ""
}

func (c toolClient) refused(name string, arguments any, code string) {
	c.t.Helper()
	if text := c.call(name, arguments, nil); !strings.HasPrefix(text, code+": ") {
		c.t.Fatalf("%s: got %q, want the refusal %s", name, text, code)
	}
}

type toolRecord struct {
	ID, Title, Revision string
	Status              struct{ ID, Name, Category string }
	Fields              []struct {
		ID       string
		ReadOnly bool
		Value    json.RawMessage
		Options  []struct{ ID, Name string }
	}
	Comments []struct{ ID, AuthorMemberID, Body string }
}

func (r toolRecord) field(id string) (json.RawMessage, bool) {
	for _, field := range r.Fields {
		if field.ID == id {
			return field.Value, true
		}
	}
	return nil, false
}

const (
	runToolsPath    = "/open/v1/agent-runtime/v1/mcp"
	memberToolsPath = "/open/v1/mcp"
)

type toolRun struct {
	member  identitybiz.TenantMember
	item    workitemmodel.Record
	agents  *agent.Service
	command agentbiz.RuntimeCommand
	ref     agentbiz.AttemptRef
	token   string
}

// The editor assigns the item to an agent, which starts to work. The agent is
// also the reviewer of the item, so it sees a field that the editor does not.
func startToolRun(t *testing.T, world authzWorkItemWorld) toolRun {
	t.Helper()
	ctx, project := world.ctx, world.project.ID
	tools := []string{"record_read", "record_search", "comment_add", "record_patch", "ask_human"}
	member, runtime := provisionRunAgent(t, world, tools...)
	item := world.ticket("Shot list", "Only for reviewers", "1", false)
	item = authzWorldResult(world.workItems.UpdateRecord(ctx, workItemActorForAPITest(t, world.admin), project, item.ID, workitemtx.UpdateRecordTxInput{
		Revision: item.Revision, RoleAssignments: map[string][]string{"review-lead": {member.ID}},
	})).require(t)
	item = authzWorldResult(world.workItems.UpdateRecord(ctx, workItemActorForAPITest(t, world.editor), project, item.ID, workitemtx.UpdateRecordTxInput{
		Revision: item.Revision, AssigneeIDs: []string{member.ID},
	})).require(t)
	agents := agent.NewService(platformdb.NewTxManager(world.db))
	subject, epoch, err := agents.ResolveRuntimeToken(ctx, world.admin.TenantID, runtime.Token)
	must(t, err)
	cmd := agentbiz.RuntimeCommand{Subject: subject, KeyEpoch: epoch, InstanceID: uuid.NewString(), RequestID: "tools", IdempotencyKey: "register"}
	authzWorldResult(agents.Register(ctx, cmd, agentbiz.RegisterInput{ProtocolVersion: 1, Profiles: []string{"storyboard"}, Models: []string{"local"}, Tools: tools})).require(t)
	cmd.IdempotencyKey = uuid.NewString()
	claim := authzWorldResult(agents.Claim(ctx, cmd, agentbiz.ClaimInput{ClaimKey: cmd.IdempotencyKey})).require(t)
	if claim == nil {
		t.Fatal("the assignment did not start a run")
	}
	cmd.IdempotencyKey = uuid.NewString()
	execution := authzWorldResult(agents.Start(ctx, cmd, claim.AttemptRef, agentbiz.StartInput{ConfigDigest: claim.ConfigDigest})).require(t)
	if execution.Mode != "execute" || execution.TriggeredBy != world.editor.MemberID || execution.RecordID != item.ID {
		t.Fatalf("unexpected run %s of %s", execution.Mode, execution.TriggeredBy)
	}
	return toolRun{member, item, agents, cmd, claim.AttemptRef, execution.Token}
}

func TestAgentRunToolsOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	ctx, project := world.ctx, world.project.ID
	run := startToolRun(t, world)
	tls := httptest.NewTLSServer(world.http.server.Config.Handler)
	defer tls.Close()
	host := authzWorldResult(orgHostForFixture(ctx, world.identity, world.admin.TenantID)).require(t)
	world.http.expectProblem("POST", runToolsPath, "Bearer "+run.token, nil, 403, "https_required")
	tools := connectTools(t, tls, host, runToolsPath, "Bearer "+run.token)
	if names := tools.names(); !slices.Equal(names, []string{"ask_human", "comment_add", "record_patch", "record_read", "record_search"}) {
		t.Fatalf("tools of an assigned agent: %v", names)
	}

	hidden := world.ticket("Shot secret", "", "2", true)
	world.ticket("Shot open", "", "3", false)
	var found struct{ Items []struct{ ID, Title string } }
	if text := tools.call("record_search", map[string]any{"search": "Shot"}, &found); text != "" || len(found.Items) != 2 ||
		slices.ContainsFunc(found.Items, func(item struct{ ID, Title string }) bool { return item.ID == hidden.ID }) {
		t.Fatalf("search: %q %+v", text, found)
	}
	tools.refused("record_read", map[string]any{"recordId": hidden.ID}, "record_not_found")

	read := func() toolRecord {
		t.Helper()
		var record toolRecord
		if text := tools.call("record_read", map[string]any{}, &record); text != "" {
			t.Fatal(text)
		}
		return record
	}
	record := read()
	// The agent alone could read the notes. The member it works for cannot.
	if _, leaked := record.field("notes-world"); leaked || record.ID != run.item.ID || record.Status.Name != "待处理" {
		t.Fatalf("record of the run: %+v", record)
	}
	if state, ok := record.field("state-world"); !ok || string(state) != `"done-world"` {
		t.Fatalf("state is %s", state)
	}

	var added, again struct{ CommentID string }
	for _, result := range []any{&added, &again} {
		if text := tools.call("comment_add", map[string]any{"body": "Three shots are missing."}, result); text != "" {
			t.Fatal(text)
		}
	}
	if added.CommentID == "" || added != again {
		t.Fatalf("a repeated comment: %+v %+v", added, again)
	}
	tools.refused("record_patch", map[string]any{"revision": record.Revision, "values": map[string]any{"notes-world": "changed"}}, "field_write_forbidden")
	tools.refused("record_patch", map[string]any{"revision": strings.Repeat("0", 64), "title": "Old"}, "stale_revision")
	var patched struct{ Revision string }
	if text := tools.call("record_patch", map[string]any{
		"revision": record.Revision, "title": "Shot list, checked", "values": map[string]any{"rank-world": 7},
	}, &patched); text != "" {
		t.Fatal(text)
	}
	tools.refused("record_patch", map[string]any{"revision": record.Revision, "title": "Again"}, "stale_revision")
	record = read()
	if rank, _ := record.field("rank-world"); record.Title != "Shot list, checked" || string(rank) != "7" || record.Revision != patched.Revision ||
		len(record.Comments) != 1 || record.Comments[0].AuthorMemberID != run.member.ID {
		t.Fatalf("after the changes: %+v", record)
	}
	activities := authzWorldResult(run.agents.Activities(ctx, identityTestSubject(t, world.editor), project, run.ref.RunID, 0, 0)).require(t)
	evidence := 0
	for _, activity := range activities.Items {
		if activity.Kind == "tool" && activity.Origin == "server" && activity.Summary != "" {
			evidence++
		}
	}
	if evidence != 2 {
		t.Fatalf("%d changes left evidence, want one comment and one update", evidence)
	}

	var asked struct {
		Status string
		Stop   bool
	}
	if text := tools.call("ask_human", map[string]any{"question": "Day or night?"}, &asked); text != "" || !asked.Stop || asked.Status != "waiting_input" {
		t.Fatalf("question: %q %+v", text, asked)
	}
	if _, err := tools.session.CallTool(ctx, &mcp.CallToolParams{Name: "record_read"}); err == nil {
		t.Fatal("the credential still works after the question")
	}
}

// Losing the access of either member stops a change, also when the credential
// was valid a moment before.
func TestAgentRunToolsFollowAccessOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	ctx, project := world.ctx, world.project.ID
	run := startToolRun(t, world)
	credential := workitembiz.AgentRun{TenantID: world.admin.TenantID, Token: run.token, RequestID: "direct"}
	actor := workItemActorForAPITest(t, world.admin)
	title := "Changed by an agent"
	scope := authzWorldResult(run.agents.ResolveRunToken(ctx, world.admin.TenantID, run.token)).require(t)
	if !scope.Allows(agentbiz.ToolPatchRecord) || scope.Allows(agentbiz.ToolTransition) || scope.RecordID != run.item.ID {
		t.Fatalf("scope of the run: %+v", scope)
	}
	scope.Mode = "consult"
	if scope.Allows(agentbiz.ToolPatchRecord) || !scope.Allows(agentbiz.ToolAddComment) {
		t.Fatal("an answer to a mention must not change the item")
	}
	authzWorldResult(world.definitions.SetProjectMember(ctx, world.adminActor, project, world.editor.MemberID, "viewer")).require(t)
	current := authzWorldResult(world.workItems.Record(ctx, actor, project, run.item.ID)).require(t)
	if _, err := world.workItems.UpdateAsAgent(ctx, credential, workitembiz.AgentUpdateInput{Title: &title, Revision: current.WorkItemRevision}); err == nil {
		t.Fatal("the agent changed an item that its member can only read")
	}
	if _, err := world.workItems.CommentAsAgent(ctx, credential, "Still here?", "one"); err == nil {
		t.Fatal("the agent commented for a member who can only read")
	}
	after := authzWorldResult(world.workItems.Record(ctx, actor, project, run.item.ID)).require(t)
	comments := authzWorldResult(world.workItems.RecordComments(ctx, actor, project, run.item.ID, workitembiz.RecordPageQuery{})).require(t)
	if after.Title != "Shot list" || len(comments.Items) != 0 {
		t.Fatalf("refused commands left changes: %q, %d comments", after.Title, len(comments.Items))
	}
	ended := authzWorldResult(run.agents.Run(ctx, identityTestSubject(t, world.admin), project, run.ref.RunID)).require(t)
	if ended.Status != "cancelled" || ended.Reason != "access_revoked" {
		t.Fatalf("the run is %s (%s)", ended.Status, ended.Reason)
	}
}

func TestMemberToolsOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	ctx, project := world.ctx, world.project.ID
	item := world.ticket("Plan the shoot", "Only for reviewers", "1", false)
	host := authzWorldResult(orgHostForFixture(ctx, world.identity, world.admin.TenantID)).require(t)
	connect := func(token string) toolClient { return connectTools(t, world.http.server, host, memberToolsPath, token) }
	editor := connect(world.reader)
	if names := editor.names(); !slices.Equal(names, []string{"comment_add", "my_work", "record_patch", "record_read", "record_search"}) {
		t.Fatalf("tools of a member: %v", names)
	}
	target := map[string]any{"projectId": project, "recordId": item.ID}
	with := func(extra map[string]any) map[string]any {
		arguments := map[string]any{}
		for _, part := range []map[string]any{target, extra} {
			for key, value := range part {
				arguments[key] = value
			}
		}
		return arguments
	}
	var record toolRecord
	if text := editor.call("record_read", target, &record); text != "" {
		t.Fatal(text)
	}
	if _, leaked := record.field("notes-world"); leaked {
		t.Fatal("a member read a field of reviewers")
	}
	if text := editor.call("record_patch", with(map[string]any{"revision": record.Revision, "values": map[string]any{"rank-world": 4}}), nil); text != "" {
		t.Fatal(text)
	}
	if text := editor.call("comment_add", with(map[string]any{"body": "Done."}), nil); text != "" {
		t.Fatal(text)
	}
	viewer := connect(world.readOnly)
	viewer.refused("comment_add", with(map[string]any{"body": "Me too."}), "project_read_only")
	viewer.refused("record_read", map[string]any{"projectId": project, "recordId": "nope"}, "invalid_record")
	if text := viewer.call("record_search", map[string]any{"projectId": project, "limit": 51}, nil); !strings.HasPrefix(text, "invalid_limit: ") {
		t.Fatalf("limit: %q", text)
	}
	var waiting struct{ Items []struct{ ID string } }
	if text := editor.call("my_work", map[string]any{}, &waiting); text != "" || len(waiting.Items) != 0 {
		t.Fatalf("my work: %q %+v", text, waiting)
	}

	// A token of an agent member stays read-only. Only a run can write for it.
	member, _ := provisionRunAgent(t, world)
	legacy := authzWorldResult(world.identity.IssueMemberAccessToken(ctx, identityTestSubject(t, world.admin), member.ID, identitybiz.IssueMemberAccessTokenInput{Name: "Agent"})).require(t)
	world.http.expectProblem("POST", memberToolsPath, "Bearer "+legacy.Token, nil, 403, "agent_token_read_only")
	world.http.expectProblem("POST", memberToolsPath, "", nil, 401, "unauthenticated")
}
