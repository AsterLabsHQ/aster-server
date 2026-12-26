package importexport

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"slices"
	"strings"
	"time"

	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
)

const (
	recordImportExecuteBatchSize   = 100
	recordImportBatchTimeBudget    = 200 * time.Millisecond
	maxRecordImportAttempts        = 10
	maxConcurrentImportsPerProject = 1
	maxConcurrentImportsPerTenant  = 3
	maxIncompleteImportsPerProject = 20
	maxIncompleteImportsPerApp     = 40
)

const recordImportActiveScopeSQL = `s.expires_at > statement_timestamp() AND EXISTS (
	SELECT 1 FROM active_projects p WHERE (p.tenant_id,p.id) = (s.tenant_id,s.project_id))`

const recordImportBlockedLeaseSQL = `EXISTS (SELECT 1 FROM background_job_leases lease
	WHERE (lease.queue_kind,lease.tenant_id,lease.scope_id,lease.job_key)=('record_import',s.tenant_id,s.project_id,s.id::text)
	AND lease.blocked_at IS NOT NULL)`

const recordImportLiveSessionSQL = recordImportActiveScopeSQL + ` AND NOT ` + recordImportBlockedLeaseSQL

const recordImportQueuedSessionSQL = `s.queued_at IS NOT NULL AND s.status IN ('pending','running')
	AND ` + recordImportLiveSessionSQL

func validRecordImportPreviewHash(hash string) bool {
	if len(hash) != 64 {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil && hash == strings.ToLower(hash)
}

func (s *Service) ApplyRecordImport(ctx context.Context, actor importexportbiz.Actor, projectID, importID string, input importexportbiz.ApplyRecordImportInput) (importexportbiz.RecordImportSession, error) {
	if err := s.collaborators.RejectAutomationExecution(ctx, actor); err != nil {
		return importexportbiz.RecordImportSession{}, err
	}
	if !configIdentifier.MatchString(projectID) {
		return importexportbiz.RecordImportSession{}, missing("project_not_found", "项目不存在或无法访问")
	}
	if !importexportbiz.ValidRecordImportID(importID) {
		return importexportbiz.RecordImportSession{}, recordImportNotFound()
	}
	key := strings.TrimSpace(input.IdempotencyKey)
	if len(key) == 0 || len(key) > 128 {
		return importexportbiz.RecordImportSession{}, invalid("invalid_idempotency_key", "执行导入须提供 1 至 128 字节的幂等键")
	}
	hash := strings.TrimSpace(input.PreviewHash)
	if !validRecordImportPreviewHash(hash) {
		return importexportbiz.RecordImportSession{}, invalid("invalid_preview_hash", "请提供有效的预览校验值 previewHash")
	}
	body, err := json.Marshal(struct {
		PreviewHash string `json:"previewHash"`
	}{PreviewHash: hash})
	if err != nil {
		return importexportbiz.RecordImportSession{}, err
	}
	requestHash := sha256.Sum256(body)

	execution := s.collaborators.Execution
	return inTransaction(ctx, s.tx, nil, func(tx *sql.Tx) (importexportbiz.RecordImportSession, error) {
		if err := execution.LockTenantDirectory(ctx, tx, actor.TenantID()); err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		// Serialize per-tenant concurrency checks before taking any project lock.
		if err := lockRecordImportAdmission(ctx, tx, actor.TenantID()); err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		revision, err := execution.ProjectWriteRevision(ctx, tx, actor, projectID)
		if err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		if revision == 0 {
			return importexportbiz.RecordImportSession{}, conflict("project_unpublished", "项目尚未发布工作项配置")
		}
		row, err := loadRecordImportSessionRow(ctx, tx, actor.TenantID(), projectID, importID, true)
		if err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		if !sessionActorMatches(actor, row.actorMemberID, row.actorInstallationID) {
			return importexportbiz.RecordImportSession{}, recordImportNotFound()
		}
		// Idempotent replay check before mutating or checking freshness.
		if row.applyIdempotencyKey != "" {
			if row.applyIdempotencyKey != key {
				return importexportbiz.RecordImportSession{}, conflict("record_import_already_applied", "该导入会话已提交执行，不能重复提交")
			}
			if !bytes.Equal(row.applyRequestHash, requestHash[:]) {
				return importexportbiz.RecordImportSession{}, conflict("idempotency_conflict", "该幂等键已用于不同的导入执行请求")
			}
			access, err := s.collaborators.LoadAccess(ctx, tx, actor, projectID)
			if err != nil {
				return importexportbiz.RecordImportSession{}, err
			}
			session, _, err := s.projectRecordImportSession(ctx, actor, access, revision, row.session)
			return session, err
		}
		if row.session.Status != RecordImportStatusPending || row.session.QueuedAt != nil {
			return importexportbiz.RecordImportSession{}, recordImportNotEditable()
		}
		if row.session.PreviewHash == "" || row.session.PreviewConfigRevision == nil || row.session.PreviewMappingRevision == nil {
			return importexportbiz.RecordImportSession{}, conflict("import_preview_required", "请先完成预览再执行导入")
		}
		if row.session.PreviewHash != hash || *row.session.PreviewConfigRevision != revision || *row.session.PreviewMappingRevision != row.session.MappingRevision {
			return importexportbiz.RecordImportSession{}, staleRecordImportPreview()
		}
		if row.session.ValidRows <= 0 {
			if row.session.Mode == importexportbiz.RecordImportModeUpdate {
				return importexportbiz.RecordImportSession{}, conflict("nothing_to_import", "当前预览没有可更新的工作项")
			}
			return importexportbiz.RecordImportSession{}, conflict("nothing_to_import", "当前预览没有可创建的工作项")
		}
		access, err := execution.LoadWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		if err := checkImportTypeAccess(ctx, access.ProjectAccess, row.session.Mode, row.session.TypeID); err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		schema, err := s.loadRecordImportSchemaContext(ctx, actor, access.ProjectAccess, revision, row.session.Mode, row.session.TypeID)
		if err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		source, err := resolveRecordImportSource(row.session.SourceFormat)
		if err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		if !recordImportMappingsWritable(row.session.Mode, source.EvaluateMappings(schema, row.session.Columns)) {
			return importexportbiz.RecordImportSession{}, staleRecordImportPreview()
		}

		var projectActive, tenantActive int
		if err := tx.QueryRowContext(ctx, `SELECT
				COUNT(*) FILTER (WHERE s.project_id = $2),
				COUNT(*)
			FROM record_import_sessions s
			WHERE s.tenant_id = $1 AND `+recordImportQueuedSessionSQL,
			actor.TenantID(), projectID).Scan(&projectActive, &tenantActive); err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		if projectActive >= maxConcurrentImportsPerProject {
			return importexportbiz.RecordImportSession{}, conflict("record_import_concurrency_limit", "当前项目已有运行中的导入任务，请等待完成后再提交")
		}
		if tenantActive >= maxConcurrentImportsPerTenant {
			return importexportbiz.RecordImportSession{}, conflict("record_import_concurrency_limit", "当前租户同时运行的导入任务数量已达上限（3 个），请稍后再试")
		}

		var actorScopes []string
		var actorAuthorizationID sql.NullInt64
		if actor.IsApplication() {
			authorization, err := execution.SnapshotApplicationAuthorization(ctx, tx, actor, projectID)
			if err != nil {
				return importexportbiz.RecordImportSession{}, err
			}
			actorScopes = authorization.Scopes
			actorAuthorizationID = sql.NullInt64{Int64: authorization.GrantID, Valid: true}
		}
		if actorScopes == nil {
			actorScopes = []string{}
		}
		var queuedAt, updatedAt time.Time
		if err := tx.QueryRowContext(ctx, `UPDATE record_import_sessions
			SET queued_at = clock_timestamp(),
				apply_config_revision = $4,
				apply_idempotency_key = $5,
				apply_request_hash = $6,
				actor_scopes = $7::text[],
				actor_authorization_id = $8,
				available_at = clock_timestamp(),
				updated_at = GREATEST(updated_at, clock_timestamp())
			WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid
			RETURNING queued_at, updated_at`,
			actor.TenantID(), projectID, importID, revision, key, requestHash[:], actorScopes, actorAuthorizationID).Scan(&queuedAt, &updatedAt); err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		session := row.session
		session.Columns = projectRecordImportColumns(source, schema, session.HeaderMode, session.Columns, nil)
		session.QueuedAt = &queuedAt
		session.UpdatedAt = updatedAt
		return session, nil
	})
}

func lockRecordImportAdmission(ctx context.Context, tx *sql.Tx, tenantID string) error {
	_, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('record_import:' || $1))`, tenantID)
	return err
}

func checkIncompleteRecordImportLimit(ctx context.Context, tx *sql.Tx, actor importexportbiz.Actor, projectID string) error {
	// Take project buckets before installation buckets. One installation may
	// upload in multiple projects concurrently.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
		json_build_array('record_import_project_sessions', $1::text, $2::text)::text, 0))`,
		actor.TenantID(), projectID); err != nil {
		return err
	}
	installationID := actor.InstallationID()
	if installationID != "" {
		if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended(
			json_build_array('record_import_installation_sessions', $1::text, $2::text)::text, 0))`,
			actor.TenantID(), installationID); err != nil {
			return err
		}
	}
	var projectCount, appCount int
	if err := tx.QueryRowContext(ctx, `SELECT count(*) FILTER (WHERE s.project_id=$2),
		count(*) FILTER (WHERE s.actor_installation_id=$3)
		FROM record_import_sessions s WHERE s.tenant_id=$1 AND s.status IN ('pending','running')
		AND (s.project_id=$2 OR s.actor_installation_id=$3) AND `+recordImportLiveSessionSQL,
		actor.TenantID(), projectID, installationID).Scan(&projectCount, &appCount); err != nil {
		return err
	}
	if projectCount >= maxIncompleteImportsPerProject || appCount >= maxIncompleteImportsPerApp {
		return conflict("record_import_session_limit", "未完成的导入会话数量已达上限，请完成或取消已有会话")
	}
	return nil
}

func (s *Service) CancelRecordImport(ctx context.Context, actor importexportbiz.Actor, projectID, importID string) (importexportbiz.RecordImportSession, error) {
	execution := s.collaborators.Execution
	ctx = execution.BindNotificationWriter(ctx)
	if err := s.collaborators.RejectAutomationExecution(ctx, actor); err != nil {
		return importexportbiz.RecordImportSession{}, err
	}
	if !configIdentifier.MatchString(projectID) {
		return importexportbiz.RecordImportSession{}, missing("project_not_found", "项目不存在或无法访问")
	}
	if !importexportbiz.ValidRecordImportID(importID) {
		return importexportbiz.RecordImportSession{}, recordImportNotFound()
	}

	return inTransaction(ctx, s.tx, nil, func(tx *sql.Tx) (importexportbiz.RecordImportSession, error) {
		revision, err := execution.ProjectWriteRevision(ctx, tx, actor, projectID)
		if err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		if revision == 0 {
			return importexportbiz.RecordImportSession{}, conflict("project_unpublished", "项目配置尚未发布")
		}
		access, err := s.collaborators.LoadAccess(ctx, tx, actor, projectID)
		if err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		row, err := loadRecordImportSessionRow(ctx, tx, actor.TenantID(), projectID, importID, true)
		if err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		if !access.Admin && !sessionActorMatches(actor, row.actorMemberID, row.actorInstallationID) {
			return importexportbiz.RecordImportSession{}, recordImportNotFound()
		}
		switch row.session.Status {
		case RecordImportStatusCanceled, RecordImportStatusPending, RecordImportStatusRunning:
		default:
			return importexportbiz.RecordImportSession{}, conflict("record_import_not_cancelable", "导入任务已结束，无法取消")
		}
		result, _, err := s.projectRecordImportSession(ctx, actor, access, revision, row.session)
		if err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		// The locked session UUID identifies one generation, including when
		// backoff has cleared its token. Repeated cancellation is idempotent.
		if row.session.QueuedAt != nil {
			key := jobs.Key{Queue: recordImportQueue, TenantID: actor.TenantID(), ScopeID: projectID, ID: row.session.ID}
			if err := jobs.SettleTx(ctx, tx, key); err != nil {
				return importexportbiz.RecordImportSession{}, err
			}
		}
		if row.session.Status == RecordImportStatusCanceled {
			return result, nil
		}
		res, err := tx.ExecContext(ctx, `UPDATE record_import_rows
			SET execution_status = 'skipped',
				error_code = 'import_canceled',
				error_column = NULL,
				error_message = '导入任务已取消',
				processed_at = clock_timestamp()
			WHERE tenant_id = $1 AND project_id = $2 AND import_id = $3::uuid AND execution_status = 'pending'`,
			actor.TenantID(), projectID, importID)
		if err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		newlySkipped, err := res.RowsAffected()
		if err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		var canceledAt, finishedAt, updatedAt time.Time
		if err := tx.QueryRowContext(ctx, `UPDATE record_import_sessions
			SET status = $4,
				skipped_rows = skipped_rows + $5,
				canceled_at = clock_timestamp(),
				finished_at = clock_timestamp(),
				updated_at = GREATEST(updated_at, clock_timestamp())
			WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid
			RETURNING canceled_at, finished_at, updated_at`,
			actor.TenantID(), projectID, importID, RecordImportStatusCanceled, newlySkipped).Scan(&canceledAt, &finishedAt, &updatedAt); err != nil {
			return importexportbiz.RecordImportSession{}, err
		}
		result.Status = RecordImportStatusCanceled
		result.SkippedRows += int(newlySkipped)
		result.CanceledAt = &canceledAt
		result.FinishedAt = &finishedAt
		result.UpdatedAt = updatedAt
		if row.session.QueuedAt != nil {
			if err := s.appendRecordImportCompletedEvent(ctx, tx, actor, projectID, result); err != nil {
				return importexportbiz.RecordImportSession{}, err
			}
		}
		return result, nil
	})
}

func recordImportMappingsWritable(mode string, columns []importexportbiz.RecordImportColumn) bool {
	if slices.ContainsFunc(columns, func(column importexportbiz.RecordImportColumn) bool {
		return !column.Ignored && column.Status != "matched"
	}) {
		return false
	}
	return len(recordImportMappingErrors(mode, columns)) == 0
}

func staleRecordImportPreview() error {
	return conflict("stale_import_preview", "项目配置、列映射或预览结果已变化，请重新预览后再执行导入")
}
