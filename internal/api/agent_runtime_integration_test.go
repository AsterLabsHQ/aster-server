package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"

	"ones.local/backend/internal/api"
	identityapi "ones.local/backend/internal/api/identity"
	"ones.local/backend/internal/domain/agent"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/workitemkit"
)

func TestAgentRuntimeHTTPOnPostgres(t *testing.T) {
	var log bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&log, nil))
	world := newAuthzWorkItemWorld(t, kratoshttp.Filter(api.AccessLogFilter(logger)))
	ctx := world.ctx
	member, runtime := provisionRunAgent(t, world)
	assertAgentProjectPolicy(t, world, member.ID)
	agents := agent.NewService(platformdb.NewTxManager(world.db))
	tls := httptest.NewTLSServer(world.http.server.Config.Handler)
	defer tls.Close()
	host, err := orgHostForFixture(ctx, world.identity, world.admin.TenantID)
	must(t, err)
	const (
		base         = "/open/v1/agent-runtime/v1"
		instanceName = "X-Runtime-Instance-Id"
		register     = `{"protocolVersion":1,"profiles":["storyboard"],"models":["local"],"tools":["record_read","record_search","comment_read","ask_human","comment_add","record_patch","record_transition"]}`
		instruction  = "Private continuity request."
	)
	instance := uuid.NewString()
	call := func(path, key, body string, status int, code string, modify ...func(*http.Request)) []byte {
		t.Helper()
		method := http.MethodPost
		if body == "" {
			method = http.MethodGet
		}
		req, err := http.NewRequestWithContext(ctx, method, tls.URL+base+path, strings.NewReader(body))
		must(t, err)
		req.Host = host
		req.Header.Set(instanceName, instance)
		req.Header.Set("Authorization", "Bearer "+runtime.Token)
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
		}
		for _, apply := range modify {
			apply(req)
		}
		resp, err := tls.Client().Do(req)
		must(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		must(t, err)
		requestID := resp.Header.Get("X-Request-ID")
		if resp.Header.Get("Cache-Control") != "no-store" || requestID == "" {
			t.Fatalf("%s missing no-store or request ID", path)
		}
		if resp.StatusCode == 204 {
			if status != 204 || len(data) != 0 || resp.Header.Get("Retry-After") == "" || resp.Header.Get("Date") == "" {
				t.Fatalf("%s unexpected or malformed empty poll", path)
			}
			return nil
		}
		var meta struct {
			Code, RequestID string
			ServerTime      time.Time
		}
		must(t, json.Unmarshal(data, &meta))
		if resp.StatusCode != status || meta.Code != code || requestID != meta.RequestID || status == 200 && meta.ServerTime.IsZero() {
			t.Fatalf("%s returned HTTP %d %q, want HTTP %d %q with runtime metadata", path, resp.StatusCode, meta.Code, status, code)
		}
		if status == 401 && resp.Header.Get("WWW-Authenticate") != "Bearer" {
			t.Fatalf("%s missing bearer challenge", path)
		}
		secret := status == 200 && (strings.HasSuffix(path, "/start") || strings.HasSuffix(path, "/token:rotate"))
		if bytes.Contains(data, []byte("art1_")) || bytes.Contains(data, []byte("leaseToken")) ||
			!secret && (bytes.Contains(data, []byte("aru1_")) || bytes.Contains(data, []byte(instruction)) ||
				bytes.Contains(data, []byte("Private configuration."))) {
			t.Fatalf("%s disclosed a credential or private execution input", path)
		}
		return data
	}

	world.http.expectProblem("POST", base+"/register", "Bearer "+runtime.Token, nil, 403, "https_required")
	for _, invalid := range []func(*http.Request){
		func(r *http.Request) { r.Host = testOrgPrimaryDomain },
		func(r *http.Request) { r.Host = orgTestHost("other") },
		func(r *http.Request) { r.Header.Del("Authorization") },
		func(r *http.Request) { r.Header.Set("Authorization", world.owner) },
		func(r *http.Request) { r.Header.Add("Authorization", world.owner) },
		func(r *http.Request) {
			r.AddCookie(&http.Cookie{Name: identityapi.SessionCookieName(true), Value: "session"})
		},
	} {
		call("/register", "register", register, 401, "unauthenticated", invalid)
	}
	call("/register", "", register, 400, "invalid_idempotency_key")
	call("/register", "register", register, 400, "invalid_instance_id", func(r *http.Request) { r.Header.Add(instanceName, instance) })
	call("/register", "register", register, 400, "invalid_instance_id", func(r *http.Request) { r.Header.Set(instanceName, uuid.Nil.String()) })
	call("/register", "register", strings.Replace(register, "}", `,"keyEpoch":1}`, 1), 400, "invalid_json")
	call("/register", "register", strings.Replace(register, "1", "2", 1), 422, "unsupported_protocol")
	call("/heartbeat", "beat", `{"attempts":[]}`, 409, "register_required")
	var registration agent.Registration
	must(t, json.Unmarshal(call("/register", "register", register, 200, ""), &registration))
	if registration.RuntimeID != runtime.ID || registration.KeyEpoch != runtime.KeyEpoch || registration.HeartbeatSeconds < 1 || registration.LeaseSeconds < 1 {
		t.Fatal("incorrect runtime binding or intervals")
	}
	call("/register", "register", register, 409, "instance_mismatch", func(r *http.Request) { r.Header.Set(instanceName, uuid.NewString()) })
	call("/heartbeat", "beat", `{"attempts":[{"projectId":"p","runId":"r","Attempt":1}]}`, 400, "invalid_json")
	call("/heartbeat", "beat", `{"attempts":[]}`, 200, "")
	poll := func(key string, status int) agent.ClaimResult {
		t.Helper()
		data := call("/claim", key, `{"claimKey":"`+key+`"}`, status, "")
		var result agent.ClaimResult
		if data != nil {
			must(t, json.Unmarshal(data, &result))
		}
		return result
	}
	poll(uuid.NewString(), 204)
	call("/claim", uuid.NewString(), `{"claimKey":"`+uuid.NewString()+`"}`, 400, "invalid_claim_key")
	item := world.ticket("Breakdown", "Private note", "1", false)
	_, err = world.workItems.CreateRecordComment(ctx, workItemActorForAPITest(t, world.admin), world.project.ID, item.ID,
		workitemkit.CreateRecordCommentInput{Body: "MCP reference"}, "")
	must(t, err)
	cmd := agent.Command{Subject: identityTestSubject(t, world.editor), RequestID: "runtime-http", IdempotencyKey: "manual"}
	run := authzWorldResult(agents.StartRun(ctx, cmd, world.project.ID, item.ID, agent.StartRunInput{
		AgentID: member.ID, Instruction: instruction,
	})).require(t)
	claimKey := uuid.NewString()
	claim := poll(claimKey, 200)
	if claim.RunID != run.ID || claim.ProjectID != run.ProjectID || claim.Attempt != 1 || len(claim.ConfigDigest) != 64 ||
		claim.Profile != "storyboard" || claim.LeaseUntil.IsZero() || claim.DeadlineAt.IsZero() || poll(claimKey, 200).AttemptRef != claim.AttemptRef {
		t.Fatal("missing or unstable claim")
	}
	a := "/projects/" + run.ProjectID + "/runs/" + run.ID + "/attempts/"
	call(a+"01", "", "", 400, "invalid_path")
	call(a+"2", "", "", 404, "attempt_not_found")
	call(a+"1?token=value", "", "", 400, "invalid_query")
	other := claim.AttemptRef
	other.Attempt++
	report, err := json.Marshal(agent.HeartbeatInput{Attempts: []agent.AttemptRef{claim.AttemptRef, other}})
	must(t, err)
	var heartbeat agent.HeartbeatResult
	must(t, json.Unmarshal(call("/heartbeat", "reported", string(report), 200, ""), &heartbeat))
	if len(heartbeat.Stop) != 1 || heartbeat.Stop[0] != other {
		t.Fatal("machine heartbeat did not distinguish the held attempt from an unknown attempt")
	}
	a += "1"
	call(a+"/start", "start", `{"configDigest":"`+strings.Repeat("0", 64)+`"}`, 409, "config_mismatch")
	start := `{"configDigest":"` + claim.ConfigDigest + `"}`
	var execution, rotated agent.Execution
	must(t, json.Unmarshal(call(a+"/start", "start", start, 200, ""), &execution))
	if execution.Status != "running" || execution.Stop || execution.TokenEpoch != 1 || !strings.HasPrefix(execution.Token, "aru1_") ||
		execution.TokenExpiresAt.IsZero() || execution.Config.Instructions != "Private configuration." || execution.Instruction != instruction {
		t.Fatal("start did not return the expected credential and input")
	}
	call(a+"/start", "start", start, 409, "secret_already_issued")
	call(a, "", "", 401, "unauthenticated", func(r *http.Request) { r.Header.Set("Authorization", "Bearer "+execution.Token) })
	world.http.expectProblem("GET", "/open/v1/projects", "Bearer "+execution.Token, nil, 401, "unauthenticated")
	const rotate = `{"expectedTokenEpoch":1}`
	must(t, json.Unmarshal(call(a+"/token:rotate", "rotate", rotate, 200, ""), &rotated))
	if rotated.TokenEpoch != 2 || rotated.Token == execution.Token || !strings.HasPrefix(rotated.Token, "aru1_") ||
		rotated.LeaseUntil == nil || execution.LeaseUntil == nil || !rotated.LeaseUntil.Equal(*execution.LeaseUntil) {
		t.Fatal("rotation did not replace the credential independently of the lease")
	}
	call(a+"/token:rotate", "rotate", rotate, 409, "secret_already_issued")
	call(a+"/token:rotate", "stale", rotate, 409, "token_epoch_conflict")
	var renewed, inspected agent.AttemptStatus
	must(t, json.Unmarshal(call(a+"/heartbeat", "renew", `{"heartbeatSeq":1}`, 200, ""), &renewed))
	must(t, json.Unmarshal(call(a, "", "", 200, ""), &inspected))
	if renewed.LeaseUntil == nil || inspected.LeaseUntil == nil || !renewed.LeaseUntil.Equal(*inspected.LeaseUntil) ||
		inspected.Stop || inspected.Status != "running" || inspected.TokenEpoch != 2 || inspected.AttemptRef != claim.AttemptRef {
		t.Fatal("unexpected status after renewal")
	}
	assertRunBearerIsolation(t, tls, host, rotated.Token, run.ID)
	assertAgentMCP(t, tls, host, rotated.Token, item.ID, execution.Token, runtime.Token, world.reader)
	runPath := "/open/v1/projects/" + run.ProjectID + "/agent-runs/" + run.ID
	post := func(path, auth, key, body string, status int, modify ...func(*http.Request)) agent.ActionResult {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, tls.URL+path, strings.NewReader(body))
		must(t, err)
		req.Host = host
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", auth)
		req.Header.Set("Idempotency-Key", key)
		for _, apply := range modify {
			apply(req)
		}
		resp, err := tls.Client().Do(req)
		must(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		must(t, err)
		var result agent.ActionResult
		must(t, json.Unmarshal(data, &result))
		if resp.StatusCode != status || resp.Header.Get("Cache-Control") != "no-store" || bytes.Contains(data, []byte("aru1_")) || bytes.Contains(data, []byte("Private question")) {
			var problem struct{ Code string }
			must(t, json.Unmarshal(data, &problem))
			t.Fatalf("%s HTTP %d code=%q want %d, or unsafe receipt", path, resp.StatusCode, problem.Code, status)
		}
		return result
	}
	assertInbox := func(kind string) {
		t.Helper()
		var total, intended int
		must(t, world.db.QueryRowContext(ctx, `SELECT count(*), count(*) FILTER (WHERE recipient_member_id=$2)
			FROM member_agent_notifications WHERE run_id=$1 AND kind=$3`, run.ID, world.editor.MemberID, kind).Scan(&total, &intended))
		if total != 1 || intended != 1 {
			t.Fatalf("%s notifications=%d to triggerer=%d", kind, total, intended)
		}
	}
	const question = `{"question":"Private question?"}`
	qPath, bearer := runPath+"/questions", "Bearer "+rotated.Token
	world.http.expectProblem("POST", qPath, bearer, nil, 403, "https_required")
	for _, auth := range []string{world.reader, "Bearer " + runtime.Token, "Bearer " + execution.Token} {
		post(qPath, auth, "ask", question, 401)
	}
	post(qPath, bearer, "ask", question, 401, func(r *http.Request) { r.Host = orgTestHost("other") })
	post(qPath, bearer, "ask", question, 401, func(r *http.Request) { r.Header.Add("Authorization", world.reader) })
	post(qPath, bearer, "ask", question, 401, func(r *http.Request) { r.AddCookie(&http.Cookie{Name: "session", Value: "mixed"}) })
	post(strings.Replace(qPath, run.ID, item.ID, 1), bearer, "ask", question, 404)
	post(qPath, bearer, "ask", `{"question":"private","attempt":1}`, 400)
	post(qPath+"?id=1", bearer, "ask", question, 400)
	call(a+"/activities", "batch", `{"items":[{"kind":"progress","summary":"working","origin":"server"}]}`, 400, "invalid_json")
	const batch = `{"items":[{"kind":"progress","summary":"working"}]}`
	call(a+"/activities", "batch", batch, 200, "")
	call(a+"/activities", "batch", batch, 200, "")
	const usage = `{"sampleNo":1,"inputTokens":23,"outputTokens":8,"costMicros":100,"currency":"USD"}`
	call(a+"/usage", "sample", usage, 200, "")
	call(a+"/usage", "sample", usage, 200, "")
	asked := post(qPath, bearer, "ask", question, 200)
	if asked.Status != "waiting_input" || asked.QuestionSeq < 1 {
		t.Fatalf("question receipt: %+v", asked)
	}
	post(qPath, bearer, "ask", question, 401)
	assertInbox("agent_question")
	answerPath := qPath + "/" + strconv.FormatInt(asked.QuestionSeq, 10) + ":answer"
	answer := `{"expectedRevision":` + strconv.FormatInt(asked.Revision, 10) + `,"answer":"Private reply."}`
	post(answerPath, world.owner, "admin-answer", answer, 403)
	answered := post(answerPath, world.reader, "answer", answer, 200)
	if again := post(answerPath, world.reader, "answer", answer, 200); again != answered {
		t.Fatal("answer receipt changed on replay")
	}
	if answered.Status != "queued" || answered.AnswerSeq <= asked.QuestionSeq {
		t.Fatalf("answer receipt: %+v", answered)
	}
	poll(uuid.NewString(), 204)
	call(a+"/stopped", "exit", `{}`, 200, "")
	call(a+"/stopped", "exit", `{}`, 200, "")
	next := poll(uuid.NewString(), 200)
	if next.RunID != run.ID || next.Attempt != 2 || next.Resume == nil || next.Resume.QuestionSeq != asked.QuestionSeq || next.Resume.AnswerSeq != answered.AnswerSeq || next.Resume.Answer != "" || next.Resume.Question != "" {
		t.Fatal("claim lost answer coordinates or leaked private message")
	}
	second := strings.TrimSuffix(a, "1") + "2"
	var resumed agent.Execution
	must(t, json.Unmarshal(call(second+"/start", "restart", start, 200, ""), &resumed))
	if resumed.Resume == nil || resumed.Resume.Answer != "Private reply." || resumed.Resume.Question != "Private question?" {
		t.Fatal("missing feedback on restart")
	}
	const finish = `{"status":"completed","summary":"done","usage":{"sampleNo":1,"inputTokens":4,"outputTokens":12}}`
	call(second+"/finish", "finish", finish, 200, "")
	call(second+"/finish", "finish", finish, 200, "")
	assertInbox("agent_completed")
	post(qPath, "Bearer "+resumed.Token, "ask-again", question, 401)
	cmd.IdempotencyKey = "control"
	manual := authzWorldResult(agents.StartRun(ctx, cmd, world.project.ID, item.ID, agent.StartRunInput{
		AgentID: member.ID, Instruction: instruction,
	})).require(t)
	control := strings.Replace(runPath, run.ID, manual.ID, 1)
	post(control+":cancel", world.readOnly, "cancel", `{"expectedRevision":1}`, 403)
	post(control+":suspend", world.reader, "suspend", `{"expectedRevision":1}`, 200)
	post(control+":resume", world.owner, "resume", `{"expectedRevision":2}`, 200)
	post(control+":cancel", world.reader, "cancel", `{"expectedRevision":3}`, 200)
	post(control+"/attempts/1:confirm-stopped", world.owner, "confirm", `{"expectedRevision":4,"reason":"checked"}`, 403)
	cmd.Subject, cmd.IdempotencyKey = identityTestSubject(t, world.admin), "revoke"
	authzWorldResult(agents.RevokeRuntime(ctx, cmd, runtime.ID, runtime.Revision)).require(t)
	call(a, "", "", 401, "unauthenticated")
	if !strings.Contains(log.String(), `"actor_kind":"runtime"`) || !strings.Contains(log.String(), `"runtime_id":"`+runtime.ID+`"`) {
		t.Fatal("runtime identity missing from access log")
	}
	for _, secret := range []string{"art1_", "aru1_", instance, claimKey, instruction, "Private configuration.", "Private question?", "Private reply.", "MCP reference", "Breakdown", "MCP draft"} {
		if strings.Contains(log.String(), secret) {
			t.Fatal("access log disclosed private runtime data")
		}
	}
}

// Exercise the actual router with a live R. This includes public routes, login,
// member and application routes, and every D endpoint, including future ones.
func assertRunBearerIsolation(t *testing.T, tls *httptest.Server, host, token, id string) {
	t.Helper()
	parameter := regexp.MustCompile(`\{[^}]+\}`)
	for _, entry := range api.AuthorizationHTTPEntries() {
		if entry.Method == http.MethodPost && (entry.Path == "/open/v1/projects/{projectId}/agent-runs/{runId}/questions" || entry.Path == "/mcp") {
			continue
		}
		path := parameter.ReplaceAllString(entry.Path, id)
		req, err := http.NewRequestWithContext(t.Context(), entry.Method, tls.URL+path, nil)
		must(t, err)
		req.Host = host
		req.Header.Set("Authorization", "Bearer "+token)
		resp, err := tls.Client().Do(req)
		must(t, err)
		_, err = io.Copy(io.Discard, resp.Body)
		resp.Body.Close()
		must(t, err)
		if resp.StatusCode != 401 || resp.Header.Get("WWW-Authenticate") != "Bearer" {
			t.Errorf("out-of-scope R at %s %s: HTTP %d", entry.Method, entry.Path, resp.StatusCode)
		}
	}
}
