package server_test

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/agent"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	identityapi "github.com/AsterLabsHQ/aster-server/internal/service/identity"
)

func provisionRunAgent(t *testing.T, world authzWorkItemWorld, tools ...string) (identitybiz.TenantMember, agentbiz.IssuedRuntime) {
	t.Helper()
	if len(tools) == 0 {
		tools = []string{"record_read", "ask_human"}
	}
	ctx, projectID := world.ctx, world.project.ID
	admin := identityTestSubject(t, world.admin)
	member := authzWorldResult(world.identity.CreateTenantMember(ctx, admin, "assistant", identitybiz.CreateTenantMemberInput{
		Kind: identity.MemberKindAgent, Name: "Project assistant",
	})).require(t)
	authzWorldResult(world.definitions.SetSpaceMember(ctx, world.adminActor, world.project.SpaceID, member.ID, "member")).require(t)
	authzWorldResult(world.definitions.SetProjectMember(ctx, world.adminActor, projectID, member.ID, "editor")).require(t)
	agents := agent.NewService(platformdb.NewTxManager(world.db))
	cmd := agentbiz.Command{Subject: admin, RequestID: "run-fixture", IdempotencyKey: "runtime"}
	runtime := authzWorldResult(agents.IssueRuntime(ctx, cmd, agentbiz.IssueInput{Name: "Studio"})).require(t)
	cmd.IdempotencyKey = "publish"
	authzWorldResult(agents.Publish(ctx, cmd, member.ID, agentbiz.ConfigInput{
		Enabled: true, RuntimeID: runtime.ID, Model: "local", Profile: "storyboard",
		Instructions: "Private configuration.", MCP: agentbiz.MCPConfig{Tools: tools},
	})).require(t)
	return member, runtime
}

func TestAgentRunHTTPOnPostgres(t *testing.T) {
	world := newAuthzWorkItemWorld(t)
	ctx, projectID := world.ctx, world.project.ID
	admin := identityTestSubject(t, world.admin)
	member, runtime := provisionRunAgent(t, world)
	legacy := authzWorldResult(world.identity.IssueMemberAccessToken(ctx, admin, member.ID, identitybiz.IssueMemberAccessTokenInput{
		Name: "Agent read token",
	})).require(t)
	setup := authzWorldResult(world.identity.IssuePasswordSetup(ctx, admin, world.editor.MemberID)).require(t)
	session := authzWorldResult(world.identity.CompleteMemberPasswordSetup(ctx, world.admin.TenantID,
		setup.Token, "editor fixture password")).require(t)
	const instruction = "Private request to verify continuity."
	body := `{"agentId":"` + member.ID + `","instruction":"` + instruction + `"}`
	item := world.ticket("Breakdown", "Private note", "1", false)
	project := "/open/v1/projects/" + projectID
	start := project + "/records/" + item.ID + "/agent-runs"
	runs := project + "/agent-runs"
	list := runs + "?recordId=" + item.ID
	post := func(token, csrf, key, payload string, status int, code string) agentbiz.Run {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, world.http.server.URL+start, strings.NewReader(payload))
		must(t, err)
		req.Header.Set("Content-Type", "application/json")
		if token != "" {
			req.Header.Set("Authorization", token)
		} else {
			req.AddCookie(&http.Cookie{Name: identityapi.SessionCookieName(true), Value: session.Token})
			req.Header.Set("X-CSRF-Token", csrf)
		}
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		resp, err := world.http.server.Client().Do(req)
		must(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		must(t, err)
		var problem struct{ Code string }
		must(t, json.Unmarshal(data, &problem))
		if resp.StatusCode != status || problem.Code != code || resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("start returned %d %q, want %d %q and no-store", resp.StatusCode, problem.Code, status, code)
		}
		if bytes.Contains(data, []byte("Private configuration.")) || bytes.Contains(data, []byte("art1_")) ||
			status >= 400 && bytes.Contains(data, []byte(instruction)) {
			t.Fatal("run response disclosed private input")
		}
		var result agentbiz.Run
		if status == 202 {
			must(t, json.Unmarshal(data, &result))
		}
		return result
	}

	post("", "", "same", body, 403, "csrf_token_required")
	post(world.reader, "", "", body, 400, "invalid_idempotency_key")
	post(world.readOnly, "", "same", body, 403, "trigger_denied")
	post(world.reader, "", "same", strings.Replace(body, "}", `,"mode":"execute"}`, 1), 403, "trigger_denied")
	post("Bearer "+legacy.Token, "", "same", body, 403, "agent_token_read_only")
	post("Bearer "+runtime.Token, "", "same", body, 401, "unauthenticated")
	for _, suffix := range []string{`,"triggeredBy":"other"}`, `,"mode":"draft"}`, `,"mode":""}`,
		`,"mode":null}`, `,"Instruction":"other"}`, `,"agentId":"other"}`, `,"status":"completed"}`} {
		post(world.reader, "", "same", strings.TrimSuffix(body, "}")+suffix, 400, "invalid_json")
	}
	page := func(path, auth string) agentbiz.RunPage {
		t.Helper()
		return configurationHTTPDecode[agentbiz.RunPage](world.http, "GET", path, auth, nil, 200)
	}
	if got := page(list, world.owner); got.Items == nil || len(got.Items) != 0 {
		t.Fatal("rejected manual start persisted a run")
	}

	created := post("", identityapi.MemberSessionCSRF(session.Token), "same", body, 202, "")
	if !platformid.IsValidUUIDv7(created.ID) || created.AgentID != member.ID || created.TriggeredBy != world.editor.MemberID ||
		created.RecordID != item.ID || created.ProjectID != projectID || created.TriggerKind != "manual" ||
		created.Mode != "consult" || created.Status != "queued" || created.Instruction != instruction ||
		created.LastSeq != 1 || created.Revision != 1 || created.Attempt != 0 || created.ConfigVersion != 1 {
		t.Fatal("manual run has incorrect identity, source or initial state")
	}
	if retry := post(world.reader, "", "same", body, 202, ""); retry.ID != created.ID {
		t.Fatal("member token retry of session start created another run")
	}
	post(world.reader, "", "same", strings.Replace(body, instruction, "Another request", 1), 409, "idempotency_conflict")
	// An existing consultation key cannot bypass the sole-assignee check.
	post(world.reader, "", "same", strings.Replace(body, "}", `,"mode":"execute"}`, 1), 403, "trigger_denied")
	second := post(world.owner, "", "same", strings.Replace(body, instruction, "Admin request", 1), 202, "")
	if second.ID == created.ID || second.TriggeredBy != world.admin.MemberID {
		t.Fatal("two distinct members shared a run")
	}

	detail := runs + "/" + created.ID
	activities := detail + "/activities"
	for _, path := range []string{detail, list, activities} {
		raw := world.http.request("GET", path, world.owner, nil, 200)
		if bytes.Contains(raw, []byte(instruction)) || bytes.Contains(raw, []byte("Private configuration.")) {
			t.Fatalf("%s exposed another member's instruction or configuration", path)
		}
		world.http.expectProblem("GET", path, "Bearer "+legacy.Token, nil, 403, "agent_token_read_only")
	}
	own := configurationHTTPDecode[agentbiz.Run](world.http, "GET", detail, world.reader, nil, 200)
	if own.ID != created.ID || own.Instruction != instruction {
		t.Fatal("triggering member cannot recover the instruction")
	}
	filter := list + "&status=queued&agentId=" + member.ID + "&triggeredBy=" + world.editor.MemberID
	if got := page(filter, world.readOnly); len(got.Items) != 1 || got.Items[0].ID != created.ID || got.Items[0].Instruction != "" {
		t.Fatal("filtered list did not preserve visibility and member boundaries")
	}
	first := page(list+"&limit=1", world.reader)
	if len(first.Items) != 1 || first.NextCursor != first.Items[0].ID || first.NextCursor == "" {
		t.Fatal("missing run page cursor")
	}
	last := page(list+"&limit=1&cursor="+first.NextCursor, world.reader)
	if len(last.Items) != 1 || last.Items[0].ID >= first.NextCursor || last.NextCursor != "" {
		t.Fatal("run cursor repeated or skipped an entry")
	}
	stream := configurationHTTPDecode[agentbiz.ActivityPage](world.http, "GET", activities+"?limit=1&after=0", world.reader, nil, 200)
	if len(stream.Items) != 1 || stream.Items[0].Seq != 1 || stream.Items[0].Origin != "server" ||
		stream.Items[0].Kind != "state" || stream.Items[0].Status != "queued" {
		t.Fatal("missing initial activity")
	}
	empty := configurationHTTPDecode[agentbiz.ActivityPage](world.http, "GET", activities+"?after=1", world.reader, nil, 200)
	if empty.Items == nil || len(empty.Items) != 0 {
		t.Fatal("activity after cursor included a previously returned entry")
	}
	for _, bad := range []string{runs, list + "&limit=201", list + "&recordId=" + item.ID, list + "&cursor=x", list + "&status=unknown",
		activities + "?after=-1", activities + "?after=9223372036854775808", activities + "?after=1&after=2",
		activities + "?limit=0", activities + "?cursor=2", runs + "/bad-id"} {
		world.http.request("GET", bad, world.reader, nil, 400)
	}

	// An ordinary comment deletion creates a second state activity. Fetch it
	// over HTTP using the first page's sequence, then check the private case.
	mention := func(recordID string) (string, string) {
		t.Helper()
		comments := project + "/records/" + recordID + "/comments"
		comment := configurationHTTPDecode[struct {
			ID       string
			Revision int64
		}](world.http, "POST", comments, world.owner, map[string]any{
			"body": "Please consult", "mentionMemberIds": []string{member.ID},
		}, 201)
		return runs + "?recordId=" + recordID + "&sourceCommentId=" + comment.ID,
			comments + "/" + comment.ID + "?revision=" + strconv.FormatInt(comment.Revision, 10)
	}
	mentioned, remove := mention(item.ID)
	world.http.request("DELETE", remove, world.owner, nil, 204)
	cancelled := page(mentioned+"&status=cancelled", world.reader)
	if len(cancelled.Items) != 1 || cancelled.Items[0].LastSeq != 2 {
		t.Fatal("comment deletion did not cancel its run")
	}
	streamPath := runs + "/" + cancelled.Items[0].ID + "/activities?limit=1"
	stream = configurationHTTPDecode[agentbiz.ActivityPage](world.http, "GET", streamPath, world.reader, nil, 200)
	if len(stream.Items) != 1 || stream.Items[0].Status != "queued" || stream.NextCursor != 1 {
		t.Fatal("first state transition missing a continuation sequence")
	}
	streamPath += "&after=" + strconv.FormatInt(stream.NextCursor, 10)
	stream = configurationHTTPDecode[agentbiz.ActivityPage](world.http, "GET", streamPath, world.reader, nil, 200)
	if len(stream.Items) != 1 || stream.Items[0].Seq != 2 || stream.Items[0].Status != "cancelled" ||
		stream.Items[0].Reason != "source_removed" || stream.NextCursor != 0 {
		t.Fatal("activity continuation lost the cancellation")
	}
	hidden := world.ticket("Hidden breakdown", "", "2", true)
	denied, _ := mention(hidden.ID)
	failed := page(denied+"&status=failed", world.owner)
	if len(failed.Items) != 1 || failed.Items[0].Reason != "trigger_denied" || failed.Items[0].EndedAt == nil {
		t.Fatal("the human cannot see the rejected mention")
	}
	for _, path := range []string{denied, runs + "/" + failed.Items[0].ID, runs + "/" + failed.Items[0].ID + "/activities"} {
		world.http.expectProblem("GET", path, world.reader, nil, 404, "agent_run_not_found")
	}

	other := otherTenantAdmin(t, world.db)
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, world.http.server.URL+detail, nil)
	must(t, err)
	request.Header.Set("Authorization", world.reader)
	request.Host, err = orgHostForFixture(ctx, world.identity, other.TenantID)
	must(t, err)
	response, err := world.http.server.Client().Do(request)
	must(t, err)
	response.Body.Close()
	if response.StatusCode != http.StatusUnauthorized {
		t.Fatal("cross-host run query reached the project")
	}
	authzWorldResult(world.definitions.SetProjectMember(ctx, world.adminActor, projectID, world.editor.MemberID, "viewer")).require(t)
	post(world.reader, "", "same", body, 403, "trigger_denied")
	must(t, world.definitions.RemoveProjectMember(ctx, world.adminActor, projectID, world.editor.MemberID))
	for _, path := range []string{detail, list, activities} {
		world.http.request("GET", path, world.reader, nil, 404)
	}
}
