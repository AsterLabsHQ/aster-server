package server_test

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	kratoshttp "github.com/go-kratos/kratos/v3/transport/http"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	"github.com/AsterLabsHQ/aster-server/internal/data/agent"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/identity"
	api "github.com/AsterLabsHQ/aster-server/internal/server"
	"github.com/AsterLabsHQ/aster-server/test/testworld/pgfixture"
)

func TestAgentAdministrationOnPostgres(t *testing.T) {
	ctx := t.Context()
	db := pgfixture.Open(t, ctx)
	ids := newIdentityTestService(db)
	const email, password = "operator@example.test", "fixture password for operator"
	owner, err := ids.CreateTenant(ctx, identity.CreateTenantInput{
		Slug: "studio", Name: "Studio", OwnerEmail: email, OwnerName: "Operator",
	})
	must(t, err)
	_, err = ids.CompleteAccountPasswordSetup(ctx, owner.Setup.Token, password)
	must(t, err)
	admin, err := authz.NewMemberSubject(owner.TenantID, owner.MemberID)
	must(t, err)
	member, err := ids.CreateTenantMember(ctx, admin, "new-agent", identitybiz.CreateTenantMemberInput{
		Kind: identity.MemberKindAgent, Name: "Studio assistant",
	})
	must(t, err)
	personal, err := ids.IssueMemberAccessToken(ctx, admin, owner.MemberID, identitybiz.IssueMemberAccessTokenInput{Name: "operator"})
	must(t, err)
	legacy, err := ids.IssueMemberAccessToken(ctx, admin, member.ID, identitybiz.IssueMemberAccessTokenInput{Name: "legacy"})
	must(t, err)

	agents := agent.NewService(platformdb.NewTxManager(db))
	handler := kratoshttp.NewServer()
	must(t, api.Register(handler, tenantHTTPConfig(db, api.Config{Identity: ids, Agents: agents}, ids)))
	server := httptest.NewTLSServer(handler)
	defer server.Close()
	client := browserFixtureClient(t, server)
	origin := "https://" + orgTestHost("studio")
	requestOrigin := origin
	var csrf string
	do := func(method, path, key, token, body string, status int, wantCode string) []byte {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, origin+path, strings.NewReader(body))
		must(t, err)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if body != "" {
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Origin", requestOrigin)
			if csrf != "" {
				req.Header.Set("X-CSRF-Token", csrf)
			}
		}
		if key != "" {
			req.Header.Set("Idempotency-Key", key)
		}
		resp, err := client.Do(req)
		must(t, err)
		defer resp.Body.Close()
		data, err := io.ReadAll(resp.Body)
		must(t, err)
		var problem struct{ Code string }
		if len(data) > 0 {
			must(t, json.Unmarshal(data, &problem))
		}
		if resp.StatusCode != status || problem.Code != wantCode {
			t.Fatalf("%s %s returned %d %q, want %d %q", method, path, resp.StatusCode, problem.Code, status, wantCode)
		}
		if strings.Contains(path, "/tenant/") && resp.Header.Get("Cache-Control") != "no-store" {
			t.Fatalf("missing no-store on %s", path)
		}
		if (status >= 400 || method == http.MethodGet) && bytes.Contains(data, []byte("art1_")) {
			t.Fatalf("credential disclosed by %s", path)
		}
		return data
	}
	const (
		session  = "/open/v1/auth/session"
		runtimes = "/open/v1/tenant/agent-runtimes"
		configs  = "/open/v1/tenant/agents"
		limits   = "/open/v1/tenant/agent-limits"
		name     = `{"name":"Studio runner"}`
		v1       = `{"expectedRevision":1}`
	)
	login, err := json.Marshal(map[string]string{"login": email, "password": password})
	must(t, err)
	do("POST", session, "", "", string(login), 204, "")
	do("POST", runtimes, "create", "", name, 403, "csrf_token_required")
	var state struct{ CSRFToken string }
	must(t, json.Unmarshal(do("GET", session, "", "", "", 200, ""), &state))
	csrf = state.CSRFToken
	requestOrigin = "https://" + orgTestHost("other")
	do("POST", runtimes, "create", "", name, 403, "invalid_origin")
	requestOrigin = origin
	do("POST", runtimes, "create", personal.Token, name, 403, "session_required")
	do("GET", runtimes, "", legacy.Token, "", 403, "agent_token_read_only")
	do("POST", runtimes, "", "", name, 400, "invalid_idempotency_key")
	do("POST", runtimes, "create", "", `{"name":"A","name":"B"}`, 400, "invalid_json")
	do("POST", runtimes, "create", "", `{"name":"A","tenantId":"other"}`, 400, "invalid_json")
	var issued agentbiz.IssuedRuntime
	must(t, json.Unmarshal(do("POST", runtimes, "create", "", name, 201, ""), &issued))
	if issued.KeyEpoch != 1 || !strings.HasPrefix(issued.Token, "art1_"+issued.ID+".") {
		t.Fatal("initial secret or runtime missing")
	}
	var replay struct{ Details agentbiz.Result }
	must(t, json.Unmarshal(do("POST", runtimes, "create", "", name, 409, "secret_already_issued"), &replay))
	if replay.Details.ID != issued.ID || replay.Details.KeyEpoch != 1 {
		t.Fatal("replay lost the original coordinates")
	}
	do("POST", runtimes, "create", "", `{"name":"Different"}`, 409, "idempotency_conflict")
	do("GET", runtimes, "", issued.Token, "", 401, "unauthenticated")
	do("POST", runtimes, "unsafe", "", `{"name":"_`+issued.Token+`_"}`, 400, "invalid_agent_runtime_name")
	do("GET", runtimes, "", personal.Token, "", 200, "")
	runtimePath := runtimes + "/" + issued.ID
	do("GET", runtimePath, "", "", "", 200, "")

	getLimits := func() agentbiz.Limits {
		t.Helper()
		var got agentbiz.Limits
		must(t, json.Unmarshal(do("GET", limits, "", "", "", 200, ""), &got))
		return got
	}
	if l := getLimits(); l.Revision != 0 || l.MaxParallel != 4 || l.MaxSeconds != 86400 {
		t.Fatal("invalid uninitialized limits")
	}
	const updateLimits = `{"expectedRevision":0,"maxParallel":3,"maxSeconds":600}`
	do("PUT", limits, "limits", "", updateLimits, 200, "")
	do("PUT", limits, "limits", "", updateLimits, 200, "")
	do("PUT", limits, "stale", "", updateLimits, 409, "revision_conflict")

	sum := sha256.Sum256([]byte("Review the task."))
	payload := `{"expectedRevision":0,"enabled":true,"runtimeId":"` + issued.ID + `","model":"local","profile":"editor","instructions":"Read the task.",
		"skills":[{"id":"review","version":"v1","sha256":"` + hex.EncodeToString(sum[:]) + `","markdown":"Review the task."}],"mcp":{"tools":["record_read"]}}`
	configPath := configs + "/" + member.ID
	do("PUT", configPath, "publish", "", strings.Replace(payload, "Read the task.", "__"+issued.Token+"__", 1), 400, "invalid_agent_config")
	do("PUT", configPath, "publish", "", strings.Replace(payload, `"tools":`, `"url":"local","tools":`, 1), 400, "invalid_json")
	do("PUT", configPath, "publish", "", strings.Replace(payload, `"id":"review"`, `"id":"other","id":"review"`, 1), 400, "invalid_json")
	do("PUT", configPath, "publish", "", strings.Replace(payload, "Review the task.", "Tampered", 1), 400, "invalid_agent_config")
	var saved agentbiz.Result
	must(t, json.Unmarshal(do("PUT", configPath, "publish", "", payload, 200, ""), &saved))
	do("PUT", configPath, "publish", "", payload, 200, "")
	if saved.Version != 1 || saved.ID != member.ID || len(saved.Digest) != 64 {
		t.Fatal("first publication must return a verifiable version")
	}
	if l := getLimits(); l.Revision != 1 || l.MaxParallel != 3 || l.MaxSeconds != 600 {
		t.Fatal("publication overwrote the organization's limits")
	}
	if b := do("GET", configs, "", personal.Token, "", 200, ""); bytes.Contains(b, []byte("instructions")) || bytes.Contains(b, []byte("markdown")) {
		t.Fatal("list disclosed the configuration body")
	}
	var detail agentbiz.Agent
	must(t, json.Unmarshal(do("GET", configPath, "", "", "", 200, ""), &detail))
	if detail.Digest != saved.Digest || len(detail.Skills) != 1 || detail.RuntimeID != issued.ID {
		t.Fatal("published configuration does not match the bound runtime")
	}
	var rotated agentbiz.IssuedRuntime
	must(t, json.Unmarshal(do("POST", runtimePath+":rotate", "rotate", "", v1, 200, ""), &rotated))
	do("POST", runtimePath+":rotate", "rotate", "", v1, 409, "secret_already_issued")
	if rotated.KeyEpoch != 2 || rotated.Token == issued.Token {
		t.Fatal("rotation did not replace the secret")
	}
	if _, _, err := agents.ResolveRuntimeToken(ctx, owner.TenantID, issued.Token); err == nil {
		t.Fatal("old credential still valid")
	}
	const v2 = `{"expectedRevision":2}`
	do("POST", runtimePath+":revoke", "revoke", "", v2, 200, "")
	do("POST", runtimePath+":revoke", "revoke", "", v2, 200, "")
	if _, _, err := agents.ResolveRuntimeToken(ctx, owner.TenantID, rotated.Token); err == nil {
		t.Fatal("revoked credential still valid")
	}
	var receipts, audits int
	must(t, db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM agent_receipts WHERE tenant_id=$1),
		(SELECT count(*) FROM agent_audits WHERE tenant_id=$1 AND actor_id=$2)`, owner.TenantID, owner.MemberID).Scan(&receipts, &audits))
	if receipts != 5 || audits != 5 {
		t.Fatalf("failed or replayed commands persisted extra data: receipts=%d audits=%d", receipts, audits)
	}
}
