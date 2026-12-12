package api_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"
	"github.com/google/uuid"

	"ones.local/backend/internal/api"
	identityapi "ones.local/backend/internal/api/identity"
	"ones.local/backend/internal/domain/agent"
	platformdb "ones.local/backend/internal/platform/db"
)

func TestAgentRuntimeHTTPOnPostgres(t *testing.T) {
	var log bytes.Buffer
	logger := slog.New(slog.NewJSONHandler(&log, nil))
	world := newAuthzWorkItemWorld(t, kratoshttp.Filter(api.AccessLogFilter(logger)))
	ctx := world.ctx
	member, runtime := provisionRunAgent(t, world)
	agents := agent.NewService(platformdb.NewTxManager(world.db))
	tls := httptest.NewTLSServer(world.http.server.Config.Handler)
	defer tls.Close()
	host, err := orgHostForFixture(ctx, world.identity, world.admin.TenantID)
	must(t, err)
	const (
		base         = "/open/v1/agent-runtime/v1"
		instanceName = "X-Runtime-Instance-Id"
		register     = `{"protocolVersion":1,"profiles":["storyboard"],"models":["local"],"tools":["record_read"]}`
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
	cmd.Subject, cmd.IdempotencyKey = identityTestSubject(t, world.admin), "revoke"
	authzWorldResult(agents.RevokeRuntime(ctx, cmd, runtime.ID, runtime.Revision)).require(t)
	call(a, "", "", 401, "unauthenticated")
	if !strings.Contains(log.String(), `"actor_kind":"runtime"`) || !strings.Contains(log.String(), `"runtime_id":"`+runtime.ID+`"`) {
		t.Fatal("runtime identity missing from access log")
	}
	for _, secret := range []string{"art1_", "aru1_", instance, claimKey, instruction, "Private configuration."} {
		if strings.Contains(log.String(), secret) {
			t.Fatal("access log disclosed private runtime data")
		}
	}
}
