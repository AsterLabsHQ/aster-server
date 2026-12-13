package agent

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func agentNotFound() error {
	return errs.Concealed("agent_not_found", "智能体不存在或无法访问")
}

func digestMismatch() error {
	return errs.Conflict("config_digest_mismatch", "智能体配置或技能摘要不一致")
}

// The member row serializes publishers even before there is an agents row.
// Both publishing and loading lock member → agent → runtime, in that order.
func lockAgentMember(ctx context.Context, tx *sql.Tx, tenantID, agentID string, publish bool) error {
	const member = `SELECT id FROM tenant_members WHERE tenant_id=$1 AND id=$2 AND kind='agent' AND status='active'`
	var row *sql.Row
	if publish {
		row = tx.QueryRowContext(ctx, member+` FOR UPDATE`, tenantID, agentID)
	} else {
		row = tx.QueryRowContext(ctx, member+` FOR SHARE`, tenantID, agentID)
	}
	var found string
	err := row.Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return agentNotFound()
	}
	return err
}

func lockActiveRuntime(ctx context.Context, tx *sql.Tx, tenantID, runtimeID string) error {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT revoked_at IS NULL AND expires_at > clock_timestamp()
		FROM (SELECT revoked_at,expires_at FROM agent_runtimes WHERE tenant_id=$1 AND id=$2 FOR SHARE) locked`,
		tenantID, runtimeID).Scan(&active)
	if errors.Is(err, sql.ErrNoRows) || err == nil && !active {
		return errs.Conflict("agent_runtime_unavailable", "运行时不可用")
	}
	return err
}

// Compare with all versions, including skills removed from the current one.
func checkSkillHistory(ctx context.Context, tx *sql.Tx, tenantID, agentID string, skills []byte) error {
	var changed bool
	err := tx.QueryRowContext(ctx, `SELECT EXISTS (
		SELECT 1 FROM agent_configs c
		CROSS JOIN LATERAL jsonb_array_elements(c.skills) prior
		JOIN jsonb_array_elements($3::jsonb) proposed
		  ON prior.value->>'id'=proposed.value->>'id' AND prior.value->>'version'=proposed.value->>'version'
		WHERE c.tenant_id=$1 AND c.agent_id=$2 AND prior.value <> proposed.value
	)`, tenantID, agentID, skills).Scan(&changed)
	if err != nil {
		return err
	}
	if changed {
		return errs.Conflict("skill_version_conflict", "技能内容已变化，请发布新的技能版本")
	}
	return nil
}

// Publish appends a verified version and advances the pointer atomically.
func (s *Service) Publish(ctx context.Context, cmd agentbiz.Command, agentID string, input agentbiz.ConfigInput) (agentbiz.Result, error) {
	if !validate.ConfigIdentifier(agentID) {
		return agentbiz.Result{}, agentNotFound()
	}
	content, digest, err := input.Normalize()
	if err != nil {
		return agentbiz.Result{}, err
	}
	skills, err := json.Marshal(content.Skills)
	if err != nil {
		return agentbiz.Result{}, err
	}
	mcp, err := json.Marshal(content.MCP)
	if err != nil {
		return agentbiz.Result{}, err
	}
	tenantID := cmd.Subject.TenantID()
	out, _, err := s.write(ctx, cmd, "agent_config.publish", agentID, input, func(tx *sql.Tx) (agentbiz.Result, error) {
		if err := lockAgentMember(ctx, tx, tenantID, agentID, true); err != nil {
			return agentbiz.Result{}, err
		}
		var revision, version int64
		err := tx.QueryRowContext(ctx, `SELECT revision,current_version FROM agents
			WHERE tenant_id=$1 AND agent_id=$2 FOR UPDATE`, tenantID, agentID).Scan(&revision, &version)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return agentbiz.Result{}, err
		}
		if revision != input.ExpectedRevision {
			return agentbiz.Result{}, revisionConflict()
		}
		if version > 0 && len(content.Skills) > 0 {
			if err := checkSkillHistory(ctx, tx, tenantID, agentID, skills); err != nil {
				return agentbiz.Result{}, err
			}
		}
		if err := lockActiveRuntime(ctx, tx, tenantID, content.RuntimeID); err != nil {
			return agentbiz.Result{}, err
		}
		if revision == 0 {
			if _, err := tx.ExecContext(ctx, `INSERT INTO agent_limits (tenant_id) VALUES ($1) ON CONFLICT DO NOTHING`, tenantID); err != nil {
				return agentbiz.Result{}, err
			}
		}
		version++
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_configs
			(tenant_id,agent_id,version,runtime_id,profile,model,instructions,skills,mcp,digest,author_id)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)`, tenantID, agentID, version, content.RuntimeID,
			content.Profile, content.Model, content.Instructions, skills, mcp, digest, cmd.Subject.MemberID())
		if err != nil {
			return agentbiz.Result{}, err
		}
		err = tx.QueryRowContext(ctx, `INSERT INTO agents
			(tenant_id,agent_id,current_version,enabled,max_parallel,max_seconds)
			VALUES ($1,$2,$3,$4,$5,$6) ON CONFLICT (tenant_id,agent_id) DO UPDATE SET
			current_version=EXCLUDED.current_version,enabled=EXCLUDED.enabled,revision=agents.revision+1,
			max_parallel=EXCLUDED.max_parallel,max_seconds=EXCLUDED.max_seconds RETURNING revision`,
			tenantID, agentID, version, input.Enabled, input.MaxParallel, input.MaxSeconds).Scan(&revision)
		if err == nil && version > 1 {
			err = shortenDeadlines(ctx, tx, tenantID, agentID, input.MaxSeconds)
		}
		return agentbiz.Result{ID: agentID, Revision: revision, Version: version, Digest: hex.EncodeToString(digest)}, err
	})
	return out, err
}

const agentSelect = `SELECT a.agent_id,a.revision,a.enabled,a.max_parallel,a.max_seconds,c.version,
	c.runtime_id,c.profile,c.model,c.instructions,c.skills,c.mcp,c.digest
	FROM agents a JOIN agent_configs c ON (c.tenant_id,c.agent_id)=(a.tenant_id,a.agent_id)
	WHERE a.tenant_id=$1`

const currentAgentSelect = agentSelect + ` AND c.version=a.current_version`

// Reject extra or misspelled fields in storage as well as invalid content.
// PostgreSQL JSONB may change object key order and whitespace.
func decodeStoredJSON(data []byte, target any) bool {
	if json.Unmarshal(data, target) != nil {
		return false
	}
	encoded, err := json.Marshal(target)
	return err == nil && validate.JSONValuesEqual(data, encoded)
}

func scanAgent(row platformdb.RowScanner) (agentbiz.Agent, error) {
	var a agentbiz.Agent
	var skills, mcp, digest []byte
	err := row.Scan(&a.ID, &a.Revision, &a.Enabled, &a.MaxParallel, &a.MaxSeconds, &a.Version,
		&a.RuntimeID, &a.Profile, &a.Model, &a.Instructions, &skills, &mcp, &digest)
	if errors.Is(err, sql.ErrNoRows) {
		return agentbiz.Agent{}, agentNotFound()
	}
	if err != nil {
		return agentbiz.Agent{}, err
	}
	if !decodeStoredJSON(skills, &a.Skills) || !decodeStoredJSON(mcp, &a.MCP) {
		return agentbiz.Agent{}, digestMismatch()
	}
	content := agentbiz.ConfigContent{
		RuntimeID: a.RuntimeID, Profile: a.Profile, Model: a.Model,
		Instructions: a.Instructions, Skills: a.Skills, MCP: a.MCP,
	}
	actual, err := content.Digest()
	if err != nil || !bytes.Equal(actual, digest) {
		return agentbiz.Agent{}, digestMismatch()
	}
	a.Digest = hex.EncodeToString(digest)
	return a, nil
}

func (s *Service) Agent(ctx context.Context, subject authz.Subject, agentID string) (agentbiz.Agent, error) {
	if !validate.ConfigIdentifier(agentID) {
		return agentbiz.Agent{}, agentNotFound()
	}
	var a agentbiz.Agent
	err := s.read(ctx, subject, func(tx *sql.Tx) error {
		var err error
		a, err = scanAgent(tx.QueryRowContext(ctx, currentAgentSelect+` AND a.agent_id=$2`, subject.TenantID(), agentID))
		return err
	})
	return a, err
}

func (s *Service) ListAgents(ctx context.Context, subject authz.Subject) ([]agentbiz.AgentSummary, error) {
	var agents []agentbiz.AgentSummary
	err := s.read(ctx, subject, func(tx *sql.Tx) error {
		rows, err := tx.QueryContext(ctx, `SELECT a.agent_id,a.revision,a.enabled,a.max_parallel,a.max_seconds,
			c.version,c.runtime_id,c.profile,c.model,c.digest
			FROM agents a JOIN agent_configs c ON (c.tenant_id,c.agent_id,c.version)=(a.tenant_id,a.agent_id,a.current_version)
			WHERE a.tenant_id=$1 ORDER BY a.agent_id`, subject.TenantID())
		if err != nil {
			return err
		}
		agents, err = platformdb.ScanRows(rows, func(row platformdb.RowScanner) (agentbiz.AgentSummary, error) {
			var a agentbiz.AgentSummary
			var digest []byte
			if err := row.Scan(&a.ID, &a.Revision, &a.Enabled, &a.MaxParallel, &a.MaxSeconds,
				&a.Version, &a.RuntimeID, &a.Profile, &a.Model, &digest); err != nil {
				return agentbiz.AgentSummary{}, err
			}
			a.Digest = hex.EncodeToString(digest)
			return a, nil
		})
		return err
	})
	if err != nil {
		return nil, err
	}
	return agents, nil
}

// LoadPinnedConfigTx verifies the exact requested version and digest in the
// caller's write transaction. Live limits apply even to older versions.
// The caller still authorizes the requester and the specific runtime.
func (s *Service) LoadPinnedConfigTx(ctx context.Context, tx *sql.Tx, tenantID, agentID string, version int64, digest string) (agentbiz.Agent, error) {
	if err := lockAgentMember(ctx, tx, tenantID, agentID, false); err != nil {
		return agentbiz.Agent{}, err
	}
	current, err := scanAgent(tx.QueryRowContext(ctx, currentAgentSelect+` AND a.agent_id=$2 FOR SHARE OF a`, tenantID, agentID))
	if err != nil {
		return agentbiz.Agent{}, err
	}
	unavailable := errs.Conflict("agent_config_unavailable", "智能体已停用、绑定已变更或工具权限已收紧")
	if !current.Enabled {
		return agentbiz.Agent{}, unavailable
	}
	if version < 1 || version > current.Version {
		return agentbiz.Agent{}, agentNotFound()
	}
	pinned := current
	if current.Version != version {
		pinned, err = scanAgent(tx.QueryRowContext(ctx, agentSelect+` AND a.agent_id=$2 AND c.version=$3`, tenantID, agentID, version))
		if err != nil {
			return agentbiz.Agent{}, err
		}
	}
	if pinned.Digest != digest {
		return agentbiz.Agent{}, digestMismatch()
	}
	if pinned.RuntimeID != current.RuntimeID {
		return agentbiz.Agent{}, unavailable
	}
	for _, tool := range pinned.MCP.Tools {
		if !slices.Contains(current.MCP.Tools, tool) {
			return agentbiz.Agent{}, unavailable
		}
	}
	if err := lockActiveRuntime(ctx, tx, tenantID, pinned.RuntimeID); err != nil {
		return agentbiz.Agent{}, err
	}
	return pinned, nil
}
