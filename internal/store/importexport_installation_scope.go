package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"maps"
	"slices"

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/importexportkit"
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
// the concrete project rows locked by the batch and their permitted lock modes.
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

func bindImportExportApplicationExecution(ctx context.Context, tx *sql.Tx, queued importexportkit.QueuedAuthorization,
	actor Principal, projects map[string]bool, proof recordImportInstallationProof,
) (context.Context, error) {
	if recordImportApplicationExecutionFrom(ctx) != nil || !proof.matches(tx, actor) ||
		queued.MemberID != "" || queued.ApplicationID != proof.subject.ApplicationID() ||
		queued.InstallationID != proof.subject.InstallationID() ||
		queued.ImportID == "" || !queued.Queued ||
		(queued.Status != "pending" && queued.Status != "running") {
		return nil, invalidApplicationToken()
	}
	grantID, err := recordImportApplicationGrantID(ctx, tx, actor, queued.ProjectID)
	if err != nil {
		return nil, err
	}
	if !queued.GrantID.Valid || queued.GrantID.Int64 != grantID {
		return nil, &Error{Code: "record_import_authorization_changed", Message: "导入所用的项目授权已变更，请重新提交导入", Status: 403}
	}
	if !projects[queued.ProjectID] {
		return nil, missing("project_not_found", "项目不存在或无法访问")
	}
	var scopes []string
	for _, scope := range []string{ApplicationScopeWorkItemsRead, ApplicationScopeWorkItemsWrite} {
		if slices.Contains(queued.Scopes, scope) && slices.Contains(proof.scopes, scope) {
			scopes = append(scopes, scope)
		}
	}
	execution := &recordImportApplicationExecution{
		proof: proof, sessionID: queued.ImportID, projects: maps.Clone(projects), scopes: scopes,
	}
	ctx = context.WithValue(ctx, recordImportApplicationExecutionKey{}, execution)
	return importexportkit.WithApplicationExecution(ctx, execution), nil
}

func snapshotImportExportApplicationAuthorization(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, projectID string) (importexportkit.ApplicationAuthorization, error) {
	principal, err := importExportPrincipal(actor)
	if err != nil {
		return importexportkit.ApplicationAuthorization{}, err
	}
	identity, err := liveApplicationIdentityForActor(ctx, tx, principal)
	if err != nil {
		return importexportkit.ApplicationAuthorization{}, err
	}
	grantID, err := recordImportApplicationGrantID(ctx, tx, principal, projectID)
	if err != nil {
		return importexportkit.ApplicationAuthorization{}, err
	}
	return importexportkit.ApplicationAuthorization{Scopes: identity.Scopes, GrantID: grantID}, nil
}

func bindImportExportApplicationDiscovery(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor, queued importexportkit.QueuedAuthorization) (context.Context, error) {
	principal, err := importExportPrincipal(actor)
	if err != nil {
		return nil, err
	}
	proof, err := loadRecordImportInstallationProof(ctx, tx, principal, false)
	if err != nil {
		return nil, err
	}
	projects, err := recordImportApplicationDiscoveryProjects(ctx, tx, principal)
	if err != nil {
		return nil, err
	}
	return bindImportExportApplicationExecution(ctx, tx, queued, principal, projects, proof)
}

func lockImportExportApplicationInstallation(ctx context.Context, tx *sql.Tx, actor importexportkit.Actor) (importexportkit.LockedInstallation, error) {
	principal, err := importExportPrincipal(actor)
	if err != nil {
		return nil, err
	}
	proof, err := loadRecordImportInstallationProof(ctx, tx, principal, true)
	if err != nil {
		return nil, err
	}
	return func(ctx context.Context, tx *sql.Tx, queued importexportkit.QueuedAuthorization, projects map[string]bool) (context.Context, error) {
		return bindImportExportApplicationExecution(ctx, tx, queued, principal, projects, proof)
	}, nil
}

func requireImportExportExecutionSession(ctx context.Context, sessionID string) error {
	if execution := recordImportApplicationExecutionFrom(ctx); execution != nil && execution.sessionID != sessionID {
		return invalidApplicationToken()
	}
	return nil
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
	canWrite, admitted := execution.projects[projectID]
	if !admitted || (write && !canWrite) {
		return missing("project_not_found", "项目不存在或无法访问")
	}
	return nil
}

// SessionID satisfies importexportkit.ApplicationExecution.
func (execution *recordImportApplicationExecution) SessionID() string {
	return execution.sessionID
}

// RequireInstallation satisfies importexportkit.ApplicationExecution so
// internal/domain/workitem authorizes queued app imports identically.
func (execution *recordImportApplicationExecution) RequireInstallation(tx *sql.Tx, subject authz.Subject, tokenDigest [32]byte, scope string, lock bool) error {
	if tx == nil || execution.proof.tx != tx || tokenDigest != [32]byte{} || subject.InstallationID() == "" || subject != execution.proof.subject || (lock && !execution.proof.locked) {
		return invalidApplicationToken()
	}
	return requireApplicationScope(execution.scopes, scope)
}

// RequireProject satisfies importexportkit.ApplicationExecution so
// internal/domain/workitem authorizes queued app project access identically.
func (execution *recordImportApplicationExecution) RequireProject(tx *sql.Tx, subject authz.Subject, tokenDigest [32]byte, projectID string, write bool) error {
	if err := execution.RequireInstallation(tx, subject, tokenDigest, "", write); err != nil {
		return err
	}
	canWrite, admitted := execution.projects[projectID]
	if !admitted || (write && !canWrite) {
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
	ids, err := queryRows(ctx, tx, scanRecordCreationProjectID, `SELECT project_id FROM application_project_grants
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
