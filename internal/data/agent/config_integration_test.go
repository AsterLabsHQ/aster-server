package agent

import (
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"reflect"
	"strings"
	"testing"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func newConfigFixture(t *testing.T) (*sql.DB, *Service, agentbiz.Command, agentbiz.ConfigInput) {
	t.Helper()
	db, cmd := newAdminFixture(t)
	execRuntimeSQL(t, db, `INSERT INTO tenant_members (tenant_id,id,kind,name)
		VALUES ('test-org','reviewer','agent','镜头复核')`)
	s := NewService(platformdb.NewTxManager(db))
	issued, err := s.IssueRuntime(t.Context(), cmd, agentbiz.IssueInput{Name: "studio-1"})
	if err != nil {
		t.Fatal(err)
	}
	input := testConfig()
	input.RuntimeID = issued.ID
	cmd.IdempotencyKey = "publish"
	return db, s, cmd, input
}

func loadConfigForTest(t *testing.T, s *Service, result agentbiz.Result) (agentbiz.Agent, error) {
	t.Helper()
	ctx := t.Context()
	var a agentbiz.Agent
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		var err error
		a, err = s.LoadPinnedConfigTx(ctx, tx, "test-org", result.ID, result.Version, result.Digest)
		return err
	})
	return a, err
}

func TestPublishConfigOnPostgres(t *testing.T) {
	db, s, cmd, input := newConfigFixture(t)
	ctx := t.Context()
	agents, err := s.ListAgents(ctx, cmd.Subject)
	if err != nil || agents == nil || len(agents) != 0 {
		t.Fatalf("unconfigured members must be absent: %v", err)
	}
	first, err := s.Publish(ctx, cmd, "reviewer", input)
	if err != nil || first.ID != "reviewer" || first.Revision != 1 || first.Version != 1 || len(first.Digest) != 64 {
		t.Fatalf("publish: %+v, %v", first, err)
	}
	limits, err := s.Limits(ctx, cmd.Subject)
	if err != nil || limits != (agentbiz.Limits{Revision: 1, MaxParallel: 4, MaxSeconds: 86400}) {
		t.Fatalf("first registration did not create tenant limits: %+v %v", limits, err)
	}
	a, err := s.Agent(ctx, cmd.Subject, first.ID)
	if err != nil || a.Digest != first.Digest || a.MaxParallel != 1 || a.MaxSeconds != 86400 ||
		a.Instructions != input.Instructions || !reflect.DeepEqual(a.Skills, input.Skills) || a.MCP.Tools[0] != "ask_human" {
		t.Fatalf("unexpected persisted agent: %+v %v", a, err)
	}
	agents, err = s.ListAgents(ctx, cmd.Subject)
	if err != nil || len(agents) != 1 || agents[0] != a.AgentSummary {
		t.Fatalf("unexpected list: %+v %v", agents, err)
	}
	summary, err := json.Marshal(agents)
	if err != nil {
		t.Fatal(err)
	}
	var audit, receipts string
	if err := db.QueryRowContext(ctx, `SELECT
		(SELECT json_agg(a)::text FROM agent_audits a WHERE tenant_id='test-org'),
		(SELECT json_agg(r)::text FROM agent_receipts r WHERE tenant_id='test-org')`).Scan(&audit, &receipts); err != nil {
		t.Fatal(err)
	}
	for _, private := range []string{"instructions", "skills", "markdown", "mcp", "ask_human", "对照参考资料", "时间与数量"} {
		if strings.Contains(string(summary)+audit+receipts, private) {
			t.Errorf("configuration body leaked into the list, receipt or audit: %s", private)
		}
	}
	original := input
	input.Model = "test-2"
	_, err = s.Publish(ctx, cmd, first.ID, input)
	requireRuntimeError(t, err, 409, "idempotency_conflict")
	cmd.IdempotencyKey = "publish-again"
	_, err = s.Publish(ctx, cmd, first.ID, input)
	requireRuntimeError(t, err, 409, "revision_conflict")
	input.ExpectedRevision = first.Revision
	input.Skills = nil
	input.MaxParallel, input.MaxSeconds = 2, 100
	second, err := s.Publish(ctx, cmd, first.ID, input)
	if err != nil || second.Revision != 2 || second.Version != 2 || second.Digest == first.Digest {
		t.Fatalf("second publish: %+v %v", second, err)
	}
	pinned, err := loadConfigForTest(t, s, first)
	if err != nil || pinned.Version != 1 || pinned.Digest != first.Digest || pinned.Model != original.Model ||
		!reflect.DeepEqual(pinned.Skills, original.Skills) || pinned.MaxParallel != 2 || pinned.MaxSeconds != 100 {
		t.Fatalf("lost immutable version or current limits: %+v %v", pinned, err)
	}
	cmd.IdempotencyKey = "publish"
	if replay, err := s.Publish(ctx, cmd, first.ID, original); err != nil || replay != first {
		t.Fatalf("lost original result: %+v %v", replay, err)
	}
	cmd.IdempotencyKey = "publish-skill"
	input.ExpectedRevision = second.Revision
	input.Skills = []agentbiz.Skill{testSkill("review", "v1.0", "更改后的技能")}
	_, err = s.Publish(ctx, cmd, first.ID, input)
	requireRuntimeError(t, err, 409, "skill_version_conflict")
	input.Skills[0].Version = "v2.0"
	third, err := s.Publish(ctx, cmd, first.ID, input)
	if err != nil || third.Version != 3 || third.Revision != 3 {
		t.Fatalf("republish with a new skill version: %+v %v", third, err)
	}
	wrong := first
	wrong.Digest = third.Digest
	_, err = loadConfigForTest(t, s, wrong)
	requireRuntimeError(t, err, 409, "config_digest_mismatch")
	wrong = first
	wrong.Version = third.Version + 1
	_, err = loadConfigForTest(t, s, wrong)
	requireRuntimeError(t, err, 404, "agent_not_found")

	// Simulate corruption with the schema owner. Even a matching outer digest
	// cannot make an invalid skill digest eligible to start.
	content, _, err := original.Normalize()
	if err != nil {
		t.Fatal(err)
	}
	content.Skills[0].Markdown = "tampered"
	encoded, err := json.Marshal(content)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(encoded)
	execRuntimeSQL(t, db, `UPDATE agent_configs SET skills=jsonb_set(skills,'{0,markdown}','"tampered"'),digest=$1
		WHERE tenant_id='test-org' AND agent_id='reviewer' AND version=1`, sum[:])
	first.Digest = hex.EncodeToString(sum[:])
	_, err = loadConfigForTest(t, s, first)
	requireRuntimeError(t, err, 409, "config_digest_mismatch")
	execRuntimeSQL(t, db, `UPDATE agent_configs SET model='other'
		WHERE tenant_id='test-org' AND agent_id='reviewer' AND version=3`)
	_, err = loadConfigForTest(t, s, third)
	requireRuntimeError(t, err, 409, "config_digest_mismatch")
}

func TestConfigBindingOnPostgres(t *testing.T) {
	db, s, cmd, input := newConfigFixture(t)
	ctx := t.Context()
	other := seedRuntimeAdmin(t, db, "other-org")
	foreign, err := s.IssueRuntime(ctx, other, agentbiz.IssueInput{Name: "studio-other"})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Publish(ctx, cmd, cmd.Subject.MemberID(), input)
	requireRuntimeError(t, err, 404, "agent_not_found")
	_, err = s.Publish(ctx, cmd, "missing", input)
	requireRuntimeError(t, err, 404, "agent_not_found")
	crossTenant := input
	crossTenant.RuntimeID = foreign.ID
	_, err = s.Publish(ctx, cmd, "reviewer", crossTenant)
	requireRuntimeError(t, err, 409, "agent_runtime_unavailable")
	limits, err := s.Limits(ctx, cmd.Subject)
	if err != nil || limits.Revision != 0 {
		t.Fatalf("failed publication initialized limits: %+v, %v", limits, err)
	}
	first, err := s.Publish(ctx, cmd, "reviewer", input)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.Agent(ctx, other.Subject, first.ID)
	requireRuntimeError(t, err, 404, "agent_not_found")
	agents, err := s.ListAgents(ctx, other.Subject)
	if err != nil || len(agents) != 0 {
		t.Fatalf("other tenant can see configuration: %+v %v", agents, err)
	}
	execRuntimeSQL(t, db, `UPDATE tenant_members SET disabled_at=clock_timestamp()
		WHERE tenant_id='test-org' AND id='reviewer'`)
	_, err = loadConfigForTest(t, s, first)
	requireRuntimeError(t, err, 404, "agent_not_found")
	input.ExpectedRevision = first.Revision
	cmd.IdempotencyKey = "next"
	_, err = s.Publish(ctx, cmd, first.ID, input)
	requireRuntimeError(t, err, 404, "agent_not_found")
	execRuntimeSQL(t, db, `UPDATE tenant_members SET disabled_at=NULL
		WHERE tenant_id='test-org' AND id='reviewer'`)
	execRuntimeSQL(t, db, `UPDATE agent_runtimes SET expires_at=clock_timestamp() WHERE tenant_id='test-org'`)
	_, err = loadConfigForTest(t, s, first)
	requireRuntimeError(t, err, 409, "agent_runtime_unavailable")
	_, err = s.Publish(ctx, cmd, first.ID, input)
	requireRuntimeError(t, err, 409, "agent_runtime_unavailable")
}

func TestPinnedConfigRespectsCurrentStateOnPostgres(t *testing.T) {
	_, s, cmd, input := newConfigFixture(t)
	ctx := t.Context()
	first, err := s.Publish(ctx, cmd, "reviewer", input)
	if err != nil {
		t.Fatal(err)
	}
	publish := func(key string) agentbiz.Result {
		t.Helper()
		input.ExpectedRevision++
		cmd.IdempotencyKey = key
		result, err := s.Publish(ctx, cmd, first.ID, input)
		if err != nil {
			t.Fatal(err)
		}
		_, err = loadConfigForTest(t, s, first)
		requireRuntimeError(t, err, 409, "agent_config_unavailable")
		return result
	}
	input.Enabled = false
	if disabled := publish("disable"); disabled.Digest != first.Digest {
		t.Error("disabling changed immutable digest")
	}
	input.Enabled = true
	original := input.MCP
	input.MCP = agentbiz.MCPConfig{Tools: []string{"record_read"}}
	publish("remove-tool")
	next, err := s.IssueRuntime(ctx, cmd, agentbiz.IssueInput{Name: "studio-2"})
	if err != nil {
		t.Fatal(err)
	}
	input.MCP = original
	input.RuntimeID = next.ID
	rebound := publish("rebind")
	if _, err = s.RevokeRuntime(ctx, cmd, next.ID, next.Revision); err != nil {
		t.Fatal(err)
	}
	_, err = loadConfigForTest(t, s, rebound)
	requireRuntimeError(t, err, 409, "agent_runtime_unavailable")
	input.ExpectedRevision = rebound.Revision
	cmd.IdempotencyKey = "bind-revoked"
	_, err = s.Publish(ctx, cmd, first.ID, input)
	requireRuntimeError(t, err, 409, "agent_runtime_unavailable")
}

func TestConcurrentAgentRegistrationOnPostgres(t *testing.T) {
	db, s, cmd, input := newConfigFixture(t)
	ctx := t.Context()
	if _, err := s.SetLimits(ctx, cmd, agentbiz.LimitsInput{MaxParallel: 3, MaxSeconds: 800}); err != nil {
		t.Fatal(err)
	}
	ready := make(chan struct{})
	results := make(chan error, 2)
	for _, key := range []string{"client-a", "client-b"} {
		go func() {
			request := cmd
			request.IdempotencyKey = key
			<-ready
			_, err := s.Publish(ctx, request, "reviewer", input)
			results <- err
		}()
	}
	close(ready)
	a, b := <-results, <-results
	if !(a == nil && errs.HasCode(b, "revision_conflict") || b == nil && errs.HasCode(a, "revision_conflict")) {
		t.Fatalf("expected a single publisher: %v %v", a, b)
	}
	var versions, audits int
	if err := db.QueryRowContext(ctx, `SELECT (SELECT count(*) FROM agent_configs),
		(SELECT count(*) FROM agent_audits WHERE operation='agent_config.publish')`).Scan(&versions, &audits); err != nil ||
		versions != 1 || audits != 1 {
		t.Fatalf("unexpected versions=%d audits=%d error=%v", versions, audits, err)
	}
	limits, err := s.Limits(ctx, cmd.Subject)
	if err != nil || limits != (agentbiz.Limits{Revision: 1, MaxParallel: 3, MaxSeconds: 800}) {
		t.Fatalf("configuration replaced prior limits: %+v %v", limits, err)
	}
}
