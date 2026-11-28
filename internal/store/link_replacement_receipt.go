package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
)

func linkReplacementDigest(relationID string, input ReplaceLinkInput) ([32]byte, error) {
	request := struct {
		RelationID string           `json:"relationId"`
		Input      ReplaceLinkInput `json:"input"`
	}{RelationID: relationID, Input: input}
	encoded, err := json.Marshal(request)
	if err != nil {
		return [32]byte{}, err
	}
	return sha256.Sum256(encoded), nil
}

// These receipt operations run under the same project write lock as the replacement.
func loadLinkReplacementReceipt(ctx context.Context, tx *sql.Tx, actor Principal, projectID, key string, digest [32]byte,
	authorize func(Link) error) (Link, bool, error) {
	if key == "" {
		return Link{}, false, nil
	}
	identityColumn, identity := "member_id", actor.MemberID
	if actor.IsApplication() {
		identityColumn, identity = "installation_id", actor.InstallationID
	}
	var previousHash, previousResponse []byte
	err := tx.QueryRowContext(ctx, `SELECT request_hash, response FROM idempotency_keys
		WHERE tenant_id = $1 AND project_id = $2 AND `+identityColumn+` = $3 AND operation = 'replace_link' AND key = $4`,
		actor.TenantID, projectID, identity, key).Scan(&previousHash, &previousResponse)
	if errors.Is(err, sql.ErrNoRows) {
		return Link{}, false, nil
	}
	if err != nil {
		return Link{}, false, err
	}
	var previous Link
	if err := json.Unmarshal(previousResponse, &previous); err != nil {
		return Link{}, false, err
	}
	// Recheck current access before returning either the result or a key conflict.
	if err := authorize(previous); err != nil {
		return Link{}, false, err
	}
	if !bytes.Equal(previousHash, digest[:]) {
		return Link{}, false, conflict("idempotency_conflict", "该幂等键已用于不同的请求")
	}
	return previous, true, nil
}

func saveLinkReplacementReceipt(ctx context.Context, tx *sql.Tx, actor Principal, projectID, key string, digest [32]byte, result Link) error {
	if key == "" {
		return nil
	}
	encoded, err := json.Marshal(result)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO idempotency_keys
		(tenant_id, project_id, member_id, installation_id, operation, key, request_hash, response)
		VALUES ($1, $2, NULLIF($3, ''), NULLIF($4, ''), 'replace_link', $5, $6, $7)`,
		actor.TenantID, projectID, actor.MemberID, actor.InstallationID, key, digest[:], string(encoded))
	return err
}
