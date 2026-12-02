package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"ones.local/backend/internal/authz"
)

// A proof is minted from the current installation in this transaction. The
// write path reads and locks it before acquiring the queue session lock.
type recordImportInstallationProof struct {
	tx      *sql.Tx
	subject authz.Subject
	scopes  []string
	locked  bool
}

func loadRecordImportInstallationProof(ctx context.Context, tx *sql.Tx, actor Principal, lock bool) (recordImportInstallationProof, error) {
	subject, err := actor.AuthorizationSubject()
	if err != nil || subject.InstallationID() == "" || actor.appTokenDigest != [32]byte{} {
		return recordImportInstallationProof{}, invalidApplicationToken()
	}
	query := `SELECT to_jsonb(authorized_scopes) FROM application_installations
		WHERE tenant_id = $1 AND id = $2 AND application_id = $3 AND revoked_at IS NULL`
	if lock {
		query += ` FOR UPDATE`
	}
	var raw []byte
	err = tx.QueryRowContext(ctx, query, subject.TenantID(), subject.InstallationID(), subject.ApplicationID()).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return recordImportInstallationProof{}, invalidApplicationToken()
	}
	if err != nil {
		return recordImportInstallationProof{}, err
	}
	var scopes []string
	if err := json.Unmarshal(raw, &scopes); err != nil {
		return recordImportInstallationProof{}, err
	}
	return recordImportInstallationProof{tx: tx, subject: subject, scopes: scopes, locked: lock}, nil
}

func (proof recordImportInstallationProof) matches(tx *sql.Tx, actor Principal) bool {
	if tx == nil || proof.tx != tx || actor.appTokenDigest != [32]byte{} {
		return false
	}
	subject, err := actor.AuthorizationSubject()
	return err == nil && subject.InstallationID() != "" && subject == proof.subject
}

// Import execution is scoped to a queued session and a specific transaction.
// Discovery can read only currently granted projects. Execution is limited to
// the concrete project rows locked by the batch.
type recordImportApplicationExecution struct {
	proof     recordImportInstallationProof
	sessionID string
	projects  map[string]bool
	scopes    []string
}

type recordImportApplicationExecutionKey struct{}

func recordImportApplicationExecutionFrom(ctx context.Context) *recordImportApplicationExecution {
	execution, _ := ctx.Value(recordImportApplicationExecutionKey{}).(*recordImportApplicationExecution)
	return execution
}

func bindRecordImportApplicationExecution(ctx context.Context, tx *sql.Tx, row recordImportSessionRow, actor Principal,
	projects map[string]bool, proof recordImportInstallationProof,
) (context.Context, error) {
	if recordImportApplicationExecutionFrom(ctx) != nil || !proof.matches(tx, actor) ||
		row.actorMemberID != "" || row.actorApplicationID != proof.subject.ApplicationID() ||
		row.actorInstallationID != proof.subject.InstallationID() ||
		row.session.ID == "" || row.session.QueuedAt == nil ||
		(row.session.Status != RecordImportStatusPending && row.session.Status != RecordImportStatusRunning) {
		return nil, invalidApplicationToken()
	}
	grantID, err := recordImportApplicationGrantID(ctx, tx, actor, row.session.ProjectID)
	if err != nil {
		return nil, err
	}
	if !row.actorAuthorizationID.Valid || row.actorAuthorizationID.Int64 != grantID {
		return nil, &Error{Code: "record_import_authorization_changed", Message: "导入所用的项目授权已变更，请重新提交导入", Status: 403}
	}
	if !projects[row.session.ProjectID] {
		return nil, missing("project_not_found", "项目不存在或无法访问")
	}
	var scopes []string
	for _, scope := range []string{ApplicationScopeWorkItemsRead, ApplicationScopeWorkItemsWrite} {
		if slices.Contains(row.actorScopes, scope) && slices.Contains(proof.scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	execution := &recordImportApplicationExecution{
		proof: proof, sessionID: row.session.ID, projects: maps.Clone(projects), scopes: scopes,
	}
	return context.WithValue(ctx, recordImportApplicationExecutionKey{}, execution), nil
}

func (execution *recordImportApplicationExecution) requireInstallation(tx *sql.Tx, actor Principal, scope string, lock bool) error {
	if !execution.proof.matches(tx, actor) || (lock && !execution.proof.locked) {
		return invalidApplicationToken()
	}
	return requireApplicationScope(execution.scopes, scope)
}

func (execution *recordImportApplicationExecution) requireProject(tx *sql.Tx, actor Principal, projectID string, write bool) error {
	if err := execution.requireInstallation(tx, actor, "", write); err != nil {
		return err
	}
	if !execution.projects[projectID] {
		return missing("project_not_found", "项目不存在或无法访问")
	}
	return nil
}

func recordImportApplicationGrantID(ctx context.Context, tx *sql.Tx, actor Principal, projectID string) (int64, error) {
	var id int64
	err := tx.QueryRowContext(ctx, `SELECT authorization_id FROM application_project_grants
		WHERE (tenant_id, installation_id, project_id) = ($1, $2, $3)`,
		actor.TenantID, actor.InstallationID, projectID).Scan(&id)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, missing("project_not_found", "项目不存在或无法访问")
	}
	return id, err
}

func recordImportApplicationDiscoveryProjects(ctx context.Context, tx *sql.Tx, actor Principal) (map[string]bool, error) {
	ids, err := queryRows(ctx, tx, scanRecordImportProjectID, `SELECT project_id FROM application_project_grants
		WHERE (tenant_id, installation_id) = ($1, $2)`, actor.TenantID, actor.InstallationID)
	if err != nil {
		return nil, err
	}
	projects := make(map[string]bool, len(ids))
	for _, id := range ids {
		projects[id] = true
	}
	return projects, nil
}

func scanRecordImportProjectID(row scanner) (string, error) {
	var id string
	err := row.Scan(&id)
	return id, err
}
