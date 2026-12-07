package definition

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/json"
	"errors"
)

func projectCreationReplay(ctx context.Context, tx *sql.Tx, actor Actor, input CreateProjectInput) (Project, [32]byte, error) {
	input.PreviewHash = ""
	payload, err := json.Marshal(input)
	if err != nil {
		return Project{}, [32]byte{}, err
	}
	requestHash := sha256.Sum256(payload)
	if err := lockCreationKey(ctx, tx, "create_project", actor, input.IdempotencyKey); err != nil {
		return Project{}, requestHash, err
	}
	var projectID string
	var priorHash []byte
	err = tx.QueryRowContext(ctx, `SELECT project_id, request_hash FROM project_creation_idempotency
		WHERE tenant_id = $1 AND member_id = $2 AND key = $3`, actor.TenantID(), actor.MemberID(), input.IdempotencyKey).
		Scan(&projectID, &priorHash)
	if errors.Is(err, sql.ErrNoRows) {
		return Project{}, requestHash, nil
	}
	if err != nil {
		return Project{}, requestHash, err
	}
	// Serialize with project member changes and check access before comparing parameters.
	project, _, _, err := projectRoleAccess(ctx, tx, actor, projectID, true)
	if err != nil {
		return Project{}, requestHash, err
	}
	if !bytes.Equal(priorHash, requestHash[:]) {
		return Project{}, requestHash, conflict("idempotency_conflict", "该幂等键已用于不同的请求")
	}
	return project, requestHash, nil
}

func lockCreationKey(ctx context.Context, tx *sql.Tx, operation string, actor Actor, key string) error {
	lock := sha256.Sum256([]byte(operation + "\x00" + actor.TenantID() + "\x00" + actor.MemberID() + "\x00" + key))
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1)`, int64(binary.BigEndian.Uint64(lock[:8])))
	return err
}
