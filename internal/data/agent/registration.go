package agent

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"math"
	"slices"
	"strconv"

	"github.com/google/uuid"

	agentbiz "github.com/AsterLabsHQ/aster-server/internal/biz/agent"
	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
)

func validRuntimeUUID(value string) bool {
	id, err := uuid.Parse(value)
	return err == nil && id != uuid.Nil && id.String() == value
}

func validateRuntimeCommand(tx *sql.Tx, cmd agentbiz.RuntimeCommand, permission string) error {
	_, err := authz.NewTenantContext(tx, cmd.Subject, cmd.Subject.TenantID(), permission)
	if err != nil || cmd.Subject.Kind() != authz.Runtime || cmd.KeyEpoch < 1 || !validRuntimeUUID(cmd.Subject.RuntimeID()) {
		return errs.Forbidden("runtime_revoked", "运行时凭据无效或已失效")
	}
	if !validRuntimeUUID(cmd.InstanceID) {
		return errs.Invalid("invalid_instance_id", "实例标识无效")
	}
	if permission != "agent_runtime.inspect" && !validate.ConfigIdentifier(cmd.IdempotencyKey) {
		return errs.Invalid("invalid_idempotency_key", "请提供有效的幂等键")
	}
	return nil
}

func validateAttemptRef(ref agentbiz.AttemptRef) error {
	if !validate.ConfigIdentifier(ref.ProjectID) || !platformid.IsValidUUIDv7(ref.RunID) || ref.Attempt < 1 || ref.Attempt > math.MaxInt32 {
		return errs.Invalid("invalid_attempt", "执行代次无效")
	}
	return nil
}

type runtimeBinding struct {
	online        bool
	capabilities  []byte
	heartbeatKeys []byte
}

// Recheck D under the same row lock as the operation. Evaluate the database
// clock after any lock wait, including a concurrent key rotation.
func (s *Service) lockRuntimeBinding(ctx context.Context, tx *sql.Tx, cmd agentbiz.RuntimeCommand, permission string) (runtimeBinding, error) {
	const binding = `WITH binding AS MATERIALIZED (
		SELECT instance_id,last_seen_at,expires_at,capabilities,heartbeat_keys FROM agent_runtimes
		WHERE tenant_id=$1 AND id=$2 AND key_epoch=$3 AND revoked_at IS NULL `
	const active = `) SELECT COALESCE(instance_id::text,''),COALESCE(last_seen_at>clock_timestamp()-$4 * interval '1 microsecond',false),
		capabilities,heartbeat_keys FROM binding WHERE expires_at>clock_timestamp()`
	tenant, runtime := cmd.Subject.TenantID(), cmd.Subject.RuntimeID()
	var row *sql.Row
	if permission == "agent_runtime.register" || permission == "agent_runtime.heartbeat" {
		row = tx.QueryRowContext(ctx, binding+`FOR UPDATE`+active, tenant, runtime, cmd.KeyEpoch, s.policy.OfflineAfter.Microseconds())
	} else {
		row = tx.QueryRowContext(ctx, binding+`FOR SHARE`+active, tenant, runtime, cmd.KeyEpoch, s.policy.OfflineAfter.Microseconds())
	}
	var b runtimeBinding
	var instance string
	err := row.Scan(&instance, &b.online, &b.capabilities, &b.heartbeatKeys)
	if errors.Is(err, sql.ErrNoRows) {
		return b, errs.Forbidden("runtime_revoked", "运行时凭据无效或已失效")
	}
	if err != nil {
		return b, err
	}
	if instance == "" && permission != "agent_runtime.register" {
		return b, errs.Conflict("register_required", "请先登记运行时实例")
	}
	if instance != "" && instance != cmd.InstanceID {
		return b, errs.Conflict("instance_mismatch", "运行时已绑定其他实例")
	}
	return b, nil
}

func (s *Service) lockBinding(ctx context.Context, tx *sql.Tx, cmd agentbiz.RuntimeCommand, online bool) (agentbiz.RegisterInput, error) {
	b, err := s.lockRuntimeBinding(ctx, tx, cmd, "")
	if err != nil {
		return agentbiz.RegisterInput{}, err
	}
	if online && !b.online {
		return agentbiz.RegisterInput{}, errs.Conflict("runtime_offline", "运行时离线，请先发送机器心跳")
	}
	var in agentbiz.RegisterInput
	err = json.Unmarshal(b.capabilities, &in)
	return in, err
}

func encodeCapabilities(in agentbiz.RegisterInput) ([]byte, error) {
	if in.ProtocolVersion != 1 {
		return nil, errs.Unprocessable("unsupported_protocol", "不支持该运行时协议版本")
	}
	invalid := errs.Invalid("invalid_capabilities", "适配器、模型或工具能力清单无效")
	if len(in.Profiles) == 0 || len(in.Models) == 0 {
		return nil, invalid
	}
	for _, list := range []*[]string{&in.Profiles, &in.Models, &in.Tools} {
		if len(*list) > 64 {
			return nil, invalid
		}
		names := append([]string{}, (*list)...)
		slices.Sort(names)
		for i, name := range names {
			if !agentbiz.ValidConfigName(name) || i > 0 && names[i-1] == name {
				return nil, invalid
			}
		}
		*list = names
	}
	return json.Marshal(in)
}

func (s *Service) Register(ctx context.Context, cmd agentbiz.RuntimeCommand, in agentbiz.RegisterInput) (agentbiz.Registration, error) {
	const permission = "agent_runtime.register"
	var result agentbiz.Registration
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := validateRuntimeCommand(tx, cmd, permission); err != nil {
			return err
		}
		caps, err := encodeCapabilities(in)
		if err != nil {
			return err
		}
		if _, err = s.lockRuntimeBinding(ctx, tx, cmd, permission); err != nil {
			return err
		}
		// The runtime row serializes first registration and retries. A delayed
		// replay cannot roll back newer capabilities or bring a machine online.
		tenant, id := cmd.Subject.TenantID(), cmd.Subject.RuntimeID()
		principal := "runtime:" + id + ":" + strconv.FormatInt(cmd.KeyEpoch, 10)
		key, hash := sourceKey(cmd.IdempotencyKey), sha256.Sum256(caps)
		var previous, outcome []byte
		err = tx.QueryRowContext(ctx, `SELECT request_hash,outcome FROM agent_receipts
			WHERE (tenant_id,principal,scope,operation,request_key)=($1,$2,$3,$4,$5)`,
			tenant, principal, cmd.InstanceID, permission, key).Scan(&previous, &outcome)
		if err == nil {
			if !bytes.Equal(previous, hash[:]) {
				return errs.Conflict("idempotency_conflict", "该幂等键已用于不同的请求")
			}
			return json.Unmarshal(outcome, &result)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		if _, err = tx.ExecContext(ctx, `UPDATE agent_runtimes SET instance_id=$3,capabilities=$4,last_seen_at=clock_timestamp()
			WHERE tenant_id=$1 AND id=$2`, tenant, id, cmd.InstanceID, caps); err != nil {
			return err
		}
		result = agentbiz.Registration{RuntimeID: id, KeyEpoch: cmd.KeyEpoch, HeartbeatSeconds: s.heartbeatSeconds(), LeaseSeconds: 45}
		outcome, err = json.Marshal(result)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO agent_receipts
			(tenant_id,principal,scope,operation,request_key,request_hash,outcome) VALUES ($1,$2,$3,$4,$5,$6,$7)`,
			tenant, principal, cmd.InstanceID, permission, key, hash[:], outcome)
		return err
	})
	if err != nil {
		return agentbiz.Registration{}, err
	}
	return result, nil
}

type heartbeatKey struct {
	Key  string `json:"key"`
	Hash string `json:"hash"`
}

// Keep a bounded retry window on the machine row. A 15s pulse must not
// produce a permanent receipt. Even retries receive current stop instructions.
func recordHeartbeat(ctx context.Context, tx *sql.Tx, cmd agentbiz.RuntimeCommand, previous, attempts []byte) error {
	var keys []heartbeatKey
	if err := json.Unmarshal(previous, &keys); err != nil {
		return err
	}
	key := sourceKey(strconv.FormatInt(cmd.KeyEpoch, 10), cmd.InstanceID, cmd.IdempotencyKey)
	hash := sourceKey(string(attempts))
	for _, k := range keys {
		if k.Key == key {
			if k.Hash != hash {
				return errs.Conflict("idempotency_conflict", "该幂等键已用于不同的请求")
			}
			return nil
		}
	}
	keys = append(keys, heartbeatKey{Key: key, Hash: hash})
	data, err := json.Marshal(keys[max(0, len(keys)-16):])
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE agent_runtimes SET last_seen_at=clock_timestamp(),heartbeat_keys=$3
		WHERE tenant_id=$1 AND id=$2`, cmd.Subject.TenantID(), cmd.Subject.RuntimeID(), data)
	return err
}

func (s *Service) Heartbeat(ctx context.Context, cmd agentbiz.RuntimeCommand, in agentbiz.HeartbeatInput) (agentbiz.HeartbeatResult, error) {
	const permission = "agent_runtime.heartbeat"
	var result agentbiz.HeartbeatResult
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := validateRuntimeCommand(tx, cmd, permission); err != nil {
			return err
		}
		if len(in.Attempts) > 128 {
			return errs.Invalid("invalid_attempt", "上报的执行代次过多")
		}
		seen := make(map[agentbiz.AttemptRef]bool, len(in.Attempts))
		for _, ref := range in.Attempts {
			if err := validateAttemptRef(ref); err != nil {
				return err
			}
			if seen[ref] {
				return errs.Invalid("invalid_attempt", "执行代次不能重复")
			}
			seen[ref] = true
		}
		b, err := s.lockRuntimeBinding(ctx, tx, cmd, permission)
		if err != nil {
			return err
		}
		attempts, err := json.Marshal(in.Attempts)
		if err != nil {
			return err
		}
		if err = recordHeartbeat(ctx, tx, cmd, b.heartbeatKeys, attempts); err != nil {
			return err
		}
		result.Stop = []agentbiz.AttemptRef{}
		if len(in.Attempts) == 0 {
			return nil
		}
		// Advisory only. The daemon cannot claim, renew or restore any lease
		// by reporting it. Unknown and foreign attempts look identical.
		rows, err := tx.QueryContext(ctx, `SELECT q."projectId",q."runId",q.attempt
			FROM jsonb_to_recordset($5::jsonb) AS q("projectId" text,"runId" uuid,attempt integer)
			WHERE NOT EXISTS (SELECT 1`+expiryFrom+`
					AND a.tenant_id=$1 AND a.runtime_id=$2 AND a.instance_id=$3 AND a.key_epoch=$4
					AND (a.project_id,a.run_id,a.attempt)=(q."projectId",q."runId",q.attempt)
					AND a.released_at IS NULL AND r.status IN ('claimed','running')
					AND r.deadline_at IS NOT NULL AND `+expiryReason+`=''
			)`, cmd.Subject.TenantID(), cmd.Subject.RuntimeID(), cmd.InstanceID, cmd.KeyEpoch, attempts)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var ref agentbiz.AttemptRef
			if err := rows.Scan(&ref.ProjectID, &ref.RunID, &ref.Attempt); err != nil {
				return err
			}
			result.Stop = append(result.Stop, ref)
		}
		return rows.Err()
	})
	if err != nil {
		return agentbiz.HeartbeatResult{}, err
	}
	return result, nil
}
