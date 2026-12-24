package definition

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

func projectCreationReplay(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, input definitionbiz.CreateProjectInput) (definitionbiz.Project, [32]byte, error) {
	input.PreviewHash = ""
	payload, err := json.Marshal(input)
	if err != nil {
		return definitionbiz.Project{}, [32]byte{}, err
	}
	requestHash := sha256.Sum256(payload)
	if err := lockCreationKey(ctx, tx, "create_project", actor, input.IdempotencyKey); err != nil {
		return definitionbiz.Project{}, requestHash, err
	}
	var projectID string
	var priorHash []byte
	err = tx.QueryRowContext(ctx, `SELECT project_id, request_hash FROM project_creation_idempotency
		WHERE tenant_id = $1 AND member_id = $2 AND key = $3`, actor.TenantID(), actor.MemberID(), input.IdempotencyKey).
		Scan(&projectID, &priorHash)
	if errors.Is(err, sql.ErrNoRows) {
		return definitionbiz.Project{}, requestHash, nil
	}
	if err != nil {
		return definitionbiz.Project{}, requestHash, err
	}
	// Serialize with project member changes and check access before comparing parameters.
	project, _, _, err := projectRoleAccess(ctx, tx, actor, projectID, true)
	if err != nil {
		return definitionbiz.Project{}, requestHash, err
	}
	if !bytes.Equal(priorHash, requestHash[:]) {
		return definitionbiz.Project{}, requestHash, conflict("idempotency_conflict", "该幂等键已用于不同的请求")
	}
	return project, requestHash, nil
}

func spaceCreationReplay(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, name, idempotencyKey string) (definitionbiz.Space, [32]byte, error) {
	payload, err := json.Marshal(struct {
		Name string `json:"name"`
	}{Name: name})
	if err != nil {
		return definitionbiz.Space{}, [32]byte{}, err
	}
	requestHash := sha256.Sum256(payload)
	if err := lockCreationKey(ctx, tx, "create_space", actor, idempotencyKey); err != nil {
		return definitionbiz.Space{}, requestHash, err
	}
	var spaceID string
	var priorHash []byte
	err = tx.QueryRowContext(ctx, `SELECT id, creation_request_hash FROM spaces
		WHERE tenant_id = $1 AND creation_idempotency_member_id = $2 AND creation_idempotency_key = $3`,
		actor.TenantID(), actor.MemberID(), idempotencyKey).Scan(&spaceID, &priorHash)
	if errors.Is(err, sql.ErrNoRows) {
		return definitionbiz.Space{}, requestHash, nil
	}
	if err != nil {
		return definitionbiz.Space{}, requestHash, err
	}
	// Serialize with space member changes and check access before comparing parameters.
	space, err := spaceAccess(ctx, tx, actor, spaceID, true)
	if err != nil {
		return definitionbiz.Space{}, requestHash, err
	}
	if !bytes.Equal(priorHash, requestHash[:]) {
		return definitionbiz.Space{}, requestHash, conflict("idempotency_conflict", "该幂等键已用于不同的请求")
	}
	return space, requestHash, nil
}

func lockCreationKey(ctx context.Context, tx *sql.Tx, operation string, actor definitionbiz.Actor, key string) error {
	lock := sha256.Sum256([]byte(operation + "\x00" + actor.TenantID() + "\x00" + actor.MemberID() + "\x00" + key))
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(binary.BigEndian.Uint64(lock[:8])))
	return err
}
