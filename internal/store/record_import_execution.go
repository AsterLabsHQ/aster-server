package store

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/csv"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/xuri/excelize/v2"
)

const (
	recordImportExecuteBatchSize   = 100
	recordImportBatchTimeBudget    = 200 * time.Millisecond
	maxRecordImportAttempts        = 10
	maxConcurrentImportsPerProject = 1
	maxConcurrentImportsPerTenant  = 3
)

type ApplyRecordImportInput struct {
	PreviewHash    string `json:"previewHash"`
	IdempotencyKey string `json:"-"`
}

type recordImportAppAuthority struct {
	tx     *sql.Tx
	scopes []string
}

// recordImportAppInstallationAccess validates an application installation during
// background import execution. It requires the live installation to remain active
// and intersects its current authorized scopes with the token scopes captured at
// Apply time so background execution can neither survive revocation nor escalate
// beyond the calling token's scopes.
func recordImportAppInstallationAccess(ctx context.Context, tx *sql.Tx, actor Principal, requiredScope string, lock bool) error {
	auth := actor.recordImportApp
	if auth == nil || auth.tx != tx || actor.MemberID != "" || actor.TenantID == "" ||
		actor.AppID == "" || actor.InstallationID == "" || actor.appTokenDigest != [32]byte{} {
		return invalidApplicationToken()
	}
	if err := requireApplicationScope(auth.scopes, requiredScope); err != nil {
		return err
	}
	query := `SELECT to_jsonb(authorized_scopes) FROM application_installations
		WHERE tenant_id = $1 AND id = $2 AND application_id = $3 AND revoked_at IS NULL`
	if lock {
		query += ` FOR UPDATE`
	}
	var scopesRaw []byte
	err := tx.QueryRowContext(ctx, query, actor.TenantID, actor.InstallationID, actor.AppID).Scan(&scopesRaw)
	if errors.Is(err, sql.ErrNoRows) {
		return invalidApplicationToken()
	}
	if err != nil {
		return err
	}
	var liveScopes []string
	if err := json.Unmarshal(scopesRaw, &liveScopes); err != nil {
		return err
	}
	return requireApplicationScope(liveScopes, requiredScope)
}

func validRecordImportPreviewHash(hash string) bool {
	if len(hash) != 64 {
		return false
	}
	_, err := hex.DecodeString(hash)
	return err == nil && hash == strings.ToLower(hash)
}

func (s *Store) ApplyRecordImport(ctx context.Context, actor Principal, projectID, importID string, input ApplyRecordImportInput) (RecordImportSession, error) {
	if automationExecutionForActor(ctx, actor) != nil {
		return RecordImportSession{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(projectID) {
		return RecordImportSession{}, missing("project_not_found", "项目不存在或无法访问")
	}
	if !ValidRecordImportID(importID) {
		return RecordImportSession{}, recordImportNotFound()
	}
	key := strings.TrimSpace(input.IdempotencyKey)
	if len(key) == 0 || len(key) > 128 {
		return RecordImportSession{}, invalid("invalid_idempotency_key", "执行导入须提供 1 至 128 字节的幂等键")
	}
	hash := strings.TrimSpace(input.PreviewHash)
	if !validRecordImportPreviewHash(hash) {
		return RecordImportSession{}, invalid("invalid_preview_hash", "请提供有效的预览校验值 previewHash")
	}
	body, err := json.Marshal(struct {
		PreviewHash string `json:"previewHash"`
	}{PreviewHash: hash})
	if err != nil {
		return RecordImportSession{}, err
	}
	requestHash := sha256.Sum256(body)

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RecordImportSession{}, err
	}
	defer tx.Rollback()

	// Serialize per-tenant concurrency checks before taking any project lock.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtext('record_import:' || $1))`, actor.TenantID); err != nil {
		return RecordImportSession{}, err
	}
	revision, err := projectRevisionForScope(ctx, tx, actor, projectID, ApplicationScopeWorkItemsWrite, true)
	if err != nil {
		return RecordImportSession{}, err
	}
	if revision == 0 {
		return RecordImportSession{}, conflict("project_unpublished", "项目尚未发布工作项配置")
	}
	row, err := loadRecordImportSessionRow(ctx, tx, actor.TenantID, projectID, importID, true)
	if err != nil {
		return RecordImportSession{}, err
	}
	if !sessionActorMatches(actor, row.actorMemberID, row.actorInstallationID) {
		return RecordImportSession{}, recordImportNotFound()
	}

	// Idempotent replay check before mutating or checking freshness.
	if row.applyIdempotencyKey != "" {
		if row.applyIdempotencyKey == key {
			if !bytes.Equal(row.applyRequestHash, requestHash[:]) {
				return RecordImportSession{}, conflict("idempotency_conflict", "该幂等键已用于不同的导入执行请求")
			}
			return row.session, tx.Commit()
		}
		return RecordImportSession{}, conflict("record_import_already_applied", "该导入会话已提交执行，不能重复提交")
	}

	if row.session.Status != RecordImportStatusPending || row.session.QueuedAt != nil {
		return RecordImportSession{}, recordImportNotEditable()
	}
	if row.session.PreviewHash == "" || row.session.PreviewConfigRevision == nil || row.session.PreviewMappingRevision == nil {
		return RecordImportSession{}, conflict("import_preview_required", "请先完成预览再执行导入")
	}
	if row.session.PreviewHash != hash ||
		*row.session.PreviewConfigRevision != revision ||
		*row.session.PreviewMappingRevision != row.session.MappingRevision {
		return RecordImportSession{}, conflict("stale_import_preview", "项目配置、列映射或预览结果已变化，请重新预览后再执行导入")
	}
	if row.session.ValidRows <= 0 {
		return RecordImportSession{}, conflict("nothing_to_import", "当前预览没有可创建的工作项")
	}

	access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordImportSession{}, err
	}
	if _, _, err := access.loadCreatableRecordType(ctx, row.session.TypeID, true); err != nil {
		return RecordImportSession{}, err
	}

	var projectActive, tenantActive int
	if err := tx.QueryRowContext(ctx, `SELECT
			COUNT(*) FILTER (WHERE project_id = $2),
			COUNT(*)
		FROM record_import_sessions
		WHERE tenant_id = $1 AND queued_at IS NOT NULL
			AND status IN ('pending', 'running') AND expires_at > clock_timestamp()`,
		actor.TenantID, projectID).Scan(&projectActive, &tenantActive); err != nil {
		return RecordImportSession{}, err
	}
	if projectActive >= maxConcurrentImportsPerProject {
		return RecordImportSession{}, conflict("record_import_concurrency_limit", "当前项目已有运行中的导入任务，请等待完成后再提交")
	}
	if tenantActive >= maxConcurrentImportsPerTenant {
		return RecordImportSession{}, conflict("record_import_concurrency_limit", "当前租户同时运行的导入任务数量已达上限（3 个），请稍后再试")
	}

	var actorScopes []string
	if actor.IsApplication() {
		identity, err := liveApplicationIdentityForActor(ctx, tx, actor)
		if err != nil {
			return RecordImportSession{}, err
		}
		actorScopes = identity.Scopes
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
			available_at = clock_timestamp(),
			updated_at = GREATEST(updated_at, clock_timestamp())
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid
		RETURNING queued_at, updated_at`,
		actor.TenantID, projectID, importID, revision, key, requestHash[:], actorScopes).Scan(&queuedAt, &updatedAt); err != nil {
		return RecordImportSession{}, err
	}
	if err := tx.Commit(); err != nil {
		return RecordImportSession{}, err
	}

	session := row.session
	session.QueuedAt = &queuedAt
	session.UpdatedAt = updatedAt
	return session, nil
}

func (s *Store) CancelRecordImport(ctx context.Context, actor Principal, projectID, importID string) (RecordImportSession, error) {
	if automationExecutionForActor(ctx, actor) != nil {
		return RecordImportSession{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(projectID) {
		return RecordImportSession{}, missing("project_not_found", "项目不存在或无法访问")
	}
	if !ValidRecordImportID(importID) {
		return RecordImportSession{}, recordImportNotFound()
	}

	var result RecordImportSession
	err := s.writeProject(ctx, actor, projectID, ApplicationScopeWorkItemsWrite, func(tx *sql.Tx, _ int64) error {
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		row, err := loadRecordImportSessionRow(ctx, tx, actor.TenantID, projectID, importID, true)
		if err != nil {
			return err
		}
		if !access.admin && !sessionActorMatches(actor, row.actorMemberID, row.actorInstallationID) {
			return recordImportNotFound()
		}
		if row.session.Status == RecordImportStatusCanceled {
			result = row.session
			return nil
		}
		if row.session.Status != RecordImportStatusPending && row.session.Status != RecordImportStatusRunning {
			return conflict("record_import_not_cancelable", "导入任务已结束，无法取消")
		}
		res, err := tx.ExecContext(ctx, `UPDATE record_import_rows
			SET execution_status = 'skipped',
				error_code = 'import_canceled',
				error_column = NULL,
				error_message = '导入任务已取消',
				processed_at = clock_timestamp()
			WHERE tenant_id = $1 AND project_id = $2 AND import_id = $3::uuid AND execution_status = 'pending'`,
			actor.TenantID, projectID, importID)
		if err != nil {
			return err
		}
		newlySkipped, err := res.RowsAffected()
		if err != nil {
			return err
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
			actor.TenantID, projectID, importID, RecordImportStatusCanceled, newlySkipped).Scan(&canceledAt, &finishedAt, &updatedAt); err != nil {
			return err
		}
		result = row.session
		result.Status = RecordImportStatusCanceled
		result.SkippedRows += int(newlySkipped)
		result.CanceledAt = &canceledAt
		result.FinishedAt = &finishedAt
		result.UpdatedAt = updatedAt
		if row.session.QueuedAt != nil {
			if err := appendRecordImportCompletedEvent(ctx, tx, actor, projectID, result); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return RecordImportSession{}, err
	}
	return result, nil
}

type queuedImportRow struct {
	rowNumber        int
	rowIndex         int
	rawCells         []string
	previewValid     sql.NullBool
	previewErrors    []RecordImportRowError
	parentRowNumber  sql.NullInt32
	parentExecStatus string
	parentRecordID   string
}

type importRowOutcome struct {
	RowNumber       int    `json:"row_number"`
	ExecutionStatus string `json:"execution_status"`
	CreatedRecordID string `json:"created_record_id"`
	ErrorCode       string `json:"error_code"`
	ErrorColumn     string `json:"error_column"`
	ErrorMessage    string `json:"error_message"`
}

func (row recordImportSessionRow) principalForTx(tenantID string, tx *sql.Tx) Principal {
	reqID := row.actorRequestID
	if reqID == "" {
		reqID = "record-import-" + row.session.ID
	}
	if row.actorInstallationID != "" {
		return Principal{
			TenantID:       tenantID,
			AppID:          row.actorApplicationID,
			InstallationID: row.actorInstallationID,
			RequestID:      reqID,
			recordImportApp: &recordImportAppAuthority{
				tx:     tx,
				scopes: slices.Clone(row.actorScopes),
			},
		}
	}
	return Principal{
		TenantID:  tenantID,
		MemberID:  row.actorMemberID,
		RequestID: reqID,
	}
}

func loadReadyImportRows(ctx context.Context, tx *sql.Tx, tenantID, projectID, importID string, limit int, forUpdate bool) ([]queuedImportRow, error) {
	query := `SELECT r.row_number, r.row_index, r.raw_cells, r.preview_valid, r.preview_errors,
			r.parent_row_number, COALESCE(p.execution_status, ''), COALESCE(p.created_record_id::text, '')
		FROM record_import_rows r
		LEFT JOIN record_import_rows p
			ON (p.tenant_id, p.project_id, p.import_id, p.row_number)
			 = (r.tenant_id, r.project_id, r.import_id, r.parent_row_number)
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.import_id = $3::uuid
			AND r.execution_status = 'pending'
			AND (r.parent_row_number IS NULL OR p.execution_status <> 'pending')
		ORDER BY r.row_index ASC
		LIMIT $4`
	if forUpdate {
		query += ` FOR UPDATE OF r`
	}
	return queryRows(ctx, tx, func(s scanner) (queuedImportRow, error) {
		var item queuedImportRow
		var rawCellsJSON, previewErrsJSON []byte
		if err := s.Scan(
			&item.rowNumber, &item.rowIndex, &rawCellsJSON, &item.previewValid, &previewErrsJSON,
			&item.parentRowNumber, &item.parentExecStatus, &item.parentRecordID,
		); err != nil {
			return queuedImportRow{}, err
		}
		if err := json.Unmarshal(rawCellsJSON, &item.rawCells); err != nil {
			return queuedImportRow{}, err
		}
		if len(previewErrsJSON) > 0 {
			if err := json.Unmarshal(previewErrsJSON, &item.previewErrors); err != nil {
				return queuedImportRow{}, err
			}
		}
		return item, nil
	}, query, tenantID, projectID, importID, limit)
}

func applyImportRowOutcomes(ctx context.Context, tx *sql.Tx, tenantID, projectID, importID string, outcomes []importRowOutcome) error {
	if len(outcomes) == 0 {
		return nil
	}
	payload, err := json.Marshal(outcomes)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE record_import_rows r
		SET execution_status = v.execution_status,
			created_record_id = NULLIF(v.created_record_id, '')::uuid,
			error_code = NULLIF(v.error_code, ''),
			error_column = NULLIF(v.error_column, ''),
			error_message = NULLIF(v.error_message, ''),
			processed_at = clock_timestamp()
		FROM jsonb_to_recordset($4::jsonb) AS v(
			row_number integer,
			execution_status text,
			created_record_id text,
			error_code text,
			error_column text,
			error_message text
		)
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.import_id = $3::uuid AND r.row_number = v.row_number`,
		tenantID, projectID, importID, string(payload))
	return err
}

func (s *Store) RunNextRecordImport(ctx context.Context) (bool, error) {
	return s.runNextRecordImportWithLimits(ctx, recordImportExecuteBatchSize, recordImportBatchTimeBudget)
}

func (s *Store) runNextRecordImportWithLimits(ctx context.Context, batchSize int, timeBudget time.Duration) (bool, error) {
	if batchSize <= 0 {
		batchSize = recordImportExecuteBatchSize
	}
	// Step 1: Select one eligible queued import session (running first to finish
	// in-progress work, or pending if within project/tenant concurrency limits).
	var tenantID, projectID, importID string
	err := s.db.QueryRowContext(ctx, `SELECT s.tenant_id, s.project_id, s.id::text
		FROM record_import_sessions s
		JOIN active_projects p ON (p.tenant_id, p.id) = (s.tenant_id, s.project_id)
		WHERE s.queued_at IS NOT NULL
			AND s.status IN ('pending', 'running')
			AND s.available_at <= clock_timestamp()
			AND s.expires_at > clock_timestamp()
			AND (
				s.status = 'running'
				OR (
					NOT EXISTS (
						SELECT 1 FROM record_import_sessions other
						WHERE other.tenant_id = s.tenant_id AND other.project_id = s.project_id
							AND other.status = 'running' AND other.id <> s.id
					)
					AND (
						SELECT COUNT(*) FROM record_import_sessions other
						WHERE other.tenant_id = s.tenant_id AND other.status = 'running'
					) < $1
				)
			)
		ORDER BY (s.status = 'running') DESC, s.available_at ASC, s.created_at ASC, s.id ASC
		LIMIT 1`, maxConcurrentImportsPerTenant).Scan(&tenantID, &projectID, &importID)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}

	// Step 2: Read-only pre-flight to load session metadata and discover any
	// peer projects (cross-space field targets / cross-project date rules) that
	// must be locked together with the anchor project in canonical order.
	sessionRow, peerTargets, dateRulePlans, preflightErr := s.preflightRecordImportBatch(ctx, tenantID, projectID, importID, batchSize)
	if preflightErr != nil {
		if errors.Is(preflightErr, sql.ErrNoRows) {
			return false, nil
		}
		return s.handleRecordImportBatchError(ctx, tenantID, projectID, importID, preflightErr)
	}

	dateRuleProjectSet := make(map[string]bool)
	for _, plan := range dateRulePlans {
		for _, peer := range plan.projects {
			dateRuleProjectSet[peer] = true
		}
	}
	dateRuleProjects := slices.Sorted(maps.Keys(dateRuleProjectSet))

	// Step 3: Execute one atomic batch transaction (up to batchSize rows or timeBudget).
	worked, batchErr := s.executeRecordImportBatch(ctx, tenantID, sessionRow, peerTargets, dateRuleProjects, dateRulePlans, batchSize, timeBudget)
	if batchErr != nil {
		return s.handleRecordImportBatchError(ctx, tenantID, projectID, importID, batchErr)
	}
	return worked, nil
}

func (s *Store) preflightRecordImportBatch(ctx context.Context, tenantID, projectID, importID string, batchSize int) (
	recordImportSessionRow, map[string]bool, map[int]createRecordDateRulePlan, error,
) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return recordImportSessionRow{}, nil, nil, err
	}
	defer tx.Rollback()

	row, err := loadRecordImportSessionRow(ctx, tx, tenantID, projectID, importID, false)
	if err != nil {
		var domain *Error
		if errors.As(err, &domain) && domain.Status == 404 {
			return recordImportSessionRow{}, nil, nil, sql.ErrNoRows
		}
		return recordImportSessionRow{}, nil, nil, err
	}
	if row.session.Status != RecordImportStatusPending && row.session.Status != RecordImportStatusRunning {
		return recordImportSessionRow{}, nil, nil, sql.ErrNoRows
	}

	actor := row.principalForTx(tenantID, tx)
	revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
	if err != nil {
		return row, nil, nil, err
	}
	if revision == 0 {
		return row, nil, nil, conflict("project_unpublished", "项目配置尚未发布")
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return row, nil, nil, err
	}
	schema, err := loadRecordImportSchemaContext(ctx, access, revision, row.session.TypeID)
	if err != nil {
		return row, nil, nil, err
	}
	source, err := resolveRecordImportSource(row.session.SourceFormat)
	if err != nil {
		return row, nil, nil, err
	}
	columns := source.EvaluateMappings(schema, row.session.Columns)
	peerTargets := make(map[string]bool)
	for _, col := range columns {
		if col.Ignored || col.Status != "matched" || col.Target == "" {
			continue
		}
		if target, ok := schema.byID[col.Target]; ok && target.Category == "cross_space_field" && target.CrossSpacePeerProjectID != "" {
			peerTargets[target.CrossSpacePeerProjectID] = true
		}
	}

	// Check whether cross-project date rules exist for this project; fast-path
	// skips per-row planning completely when no bindings exist.
	var hasDateRules bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM project_cross_project_date_rule_bindings
		WHERE (tenant_id, project_id) = ($1, $2) AND bindings <> '[]'::jsonb)`, tenantID, projectID).Scan(&hasDateRules); err != nil {
		return row, nil, nil, err
	}
	if !hasDateRules {
		return row, peerTargets, nil, tx.Commit()
	}

	readyRows, err := loadReadyImportRows(ctx, tx, tenantID, projectID, importID, batchSize, false)
	if err != nil {
		return row, nil, nil, err
	}
	members, err := loadRecordImportMemberDirectory(ctx, tx, tenantID, projectID)
	if err != nil {
		return row, nil, nil, err
	}
	defaults, err := loadProjectCrossProjectDateRuleBindings(ctx, tx, tenantID, projectID)
	if err != nil {
		return row, nil, nil, err
	}
	dateRulePlans := make(map[int]createRecordDateRulePlan)
	planByWorkflow := make(map[string]createRecordDateRulePlan)
	for _, item := range readyRows {
		if item.previewValid.Valid && !item.previewValid.Bool {
			continue
		}
		if item.parentRowNumber.Valid && item.parentExecStatus != "created" {
			continue
		}
		parsed := source.ParseRow(schema, columns, members, item.rowNumber, item.rawCells)
		if len(parsed.errors) > 0 {
			continue
		}
		values, err := recordDefaults(parsed.input.Values, schema.definition, schema.kind)
		if err != nil {
			continue
		}
		selection, err := resolveProjectCreateBusinessLine(ctx, tx, tenantID, projectID, schema.kind.BusinessLineForm, values, parsed.input.businessLineChoice(), false)
		if err != nil {
			continue
		}
		workflowID := selectRecordCreationWorkflowForBusinessLine(schema.kind, parsed.input.WorkflowID, values, selection.routingKey)
		if cached, ok := planByWorkflow[workflowID]; ok {
			dateRulePlans[item.rowNumber] = cached
			continue
		}
		wfIdx := slices.IndexFunc(schema.definition.Workflows, func(wf ProjectWorkflow) bool {
			return wf.ID == workflowID && wf.NodeFlow != nil && len(wf.NodeFlow.CrossProjectDateRulePresets) != 0
		})
		if wfIdx == -1 {
			planByWorkflow[workflowID] = createRecordDateRulePlan{}
			continue
		}
		bindings := dateRuleDefaultsForWorkflow(defaults.Bindings, workflowID)
		if len(bindings) == 0 {
			planByWorkflow[workflowID] = createRecordDateRulePlan{}
			continue
		}
		plan := createRecordDateRulePlan{workflowID: workflowID, bindings: bindings}
		plan.peers, plan.projects, plan.err = discoverCreateRecordDateRulePeers(ctx, tx, actor, projectID, bindings)
		planByWorkflow[workflowID] = plan
		dateRulePlans[item.rowNumber] = plan
	}
	return row, peerTargets, dateRulePlans, tx.Commit()
}

func (s *Store) executeRecordImportBatch(ctx context.Context, tenantID string, sessionRow recordImportSessionRow,
	peerTargets map[string]bool, dateRuleProjects []string, dateRulePlans map[int]createRecordDateRulePlan,
	batchSize int, timeBudget time.Duration,
) (bool, error) {
	projectID := sessionRow.session.ProjectID
	importID := sessionRow.session.ID
	var worked bool

	// Build a temporary actor for project locking; inside the transaction we
	// re-bind recordImportApp.tx to the active write tx before any app scope check.
	err := s.writeRecordImportBatchProjects(ctx, tenantID, sessionRow, peerTargets, dateRuleProjects, func(tx *sql.Tx, actor Principal, configRevision int64, targetsLocked, dateRuleProjectsLocked bool, lockAcquiredAt time.Time) error {
		lockedRow, err := lockRecordImportSessionSkipLocked(ctx, tx, tenantID, projectID, importID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if lockedRow.session.Status != RecordImportStatusPending && lockedRow.session.Status != RecordImportStatusRunning {
			return nil
		}
		if lockedRow.session.Status == RecordImportStatusPending {
			var projectRunning, tenantRunning int
			if err := tx.QueryRowContext(ctx, `SELECT
					COUNT(*) FILTER (WHERE project_id = $2),
					COUNT(*)
				FROM record_import_sessions
				WHERE tenant_id = $1 AND status = 'running' AND id <> $3::uuid`,
				tenantID, projectID, importID).Scan(&projectRunning, &tenantRunning); err != nil {
				return err
			}
			if projectRunning >= maxConcurrentImportsPerProject || tenantRunning >= maxConcurrentImportsPerTenant {
				return nil
			}
			if _, err := tx.ExecContext(ctx, `UPDATE record_import_sessions
				SET status = $4,
					started_at = COALESCE(started_at, clock_timestamp()),
					updated_at = GREATEST(updated_at, clock_timestamp())
				WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid`,
				tenantID, projectID, importID, RecordImportStatusRunning); err != nil {
				return err
			}
			lockedRow.session.Status = RecordImportStatusRunning
		}

		worked = true
		access, err := loadRecordWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if _, _, err := access.loadCreatableRecordType(ctx, lockedRow.session.TypeID, true); err != nil {
			return err
		}
		schema, err := loadRecordImportSchemaContext(ctx, access, configRevision, lockedRow.session.TypeID)
		if err != nil {
			return err
		}
		source, err := resolveRecordImportSource(lockedRow.session.SourceFormat)
		if err != nil {
			return err
		}
		columns := source.EvaluateMappings(schema, lockedRow.session.Columns)
		members, err := loadRecordImportMemberDirectory(ctx, tx, tenantID, projectID)
		if err != nil {
			return err
		}
		selfHierarchyRel := schema.selfHierarchyRelation()

		batch, err := loadReadyImportRows(ctx, tx, tenantID, projectID, importID, batchSize, true)
		if err != nil {
			return err
		}

		outcomes := make([]importRowOutcome, 0, len(batch))
		var createdDelta, failedDelta, skippedDelta int

		for i, item := range batch {
			// Enforce the lock-hold time budget while always processing at least
			// one row per batch to guarantee forward progress.
			if i > 0 && time.Since(lockAcquiredAt) >= timeBudget {
				break
			}
			// Case 1: #rowNumber parent failed or was skipped -> skip child with reason.
			if item.parentRowNumber.Valid && item.parentExecStatus != "created" {
				outcomes = append(outcomes, importRowOutcome{
					RowNumber:       item.rowNumber,
					ExecutionStatus: "skipped",
					ErrorCode:       "parent_row_failed",
					ErrorColumn:     importColParent,
					ErrorMessage:    fmt.Sprintf("引用的父工作项行 #%d 创建失败或已跳过，当前行已跳过", item.parentRowNumber.Int32),
				})
				skippedDelta++
				continue
			}

			// Case 2: Row already marked invalid at preview.
			if item.previewValid.Valid && !item.previewValid.Bool {
				code, col, msg := firstPreviewRowError(item.previewErrors)
				outcomes = append(outcomes, importRowOutcome{
					RowNumber:       item.rowNumber,
					ExecutionStatus: "failed",
					ErrorCode:       code,
					ErrorColumn:     col,
					ErrorMessage:    msg,
				})
				failedDelta++
				continue
			}

			// Case 3: Execute row via shared CreateRecord pipeline under a savepoint.
			if _, err := tx.ExecContext(ctx, `SAVEPOINT import_row`); err != nil {
				return err
			}
			recordID, rowErrCol, rowErr := executeSingleImportRow(
				ctx, tx, access, actor, projectID, importID, configRevision,
				source, schema, columns, members, selfHierarchyRel,
				item, dateRulePlans[item.rowNumber], targetsLocked, dateRuleProjectsLocked,
			)
			if rowErr != nil {
				var domain *Error
				if !errors.As(rowErr, &domain) || domain.Status < 400 || domain.Status >= 500 {
					return rowErr
				}
				if _, rbErr := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT import_row`); rbErr != nil {
					return errors.Join(rowErr, rbErr)
				}
				if _, relErr := tx.ExecContext(ctx, `RELEASE SAVEPOINT import_row`); relErr != nil {
					return errors.Join(rowErr, relErr)
				}
				if rowErrCol == "" {
					rowErrCol = mapPrepareErrorColumn(rowErr)
				}
				outcomes = append(outcomes, importRowOutcome{
					RowNumber:       item.rowNumber,
					ExecutionStatus: "failed",
					ErrorCode:       domain.Code,
					ErrorColumn:     rowErrCol,
					ErrorMessage:    domain.Message,
				})
				failedDelta++
				continue
			}
			if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT import_row`); err != nil {
				return err
			}
			outcomes = append(outcomes, importRowOutcome{
				RowNumber:       item.rowNumber,
				ExecutionStatus: "created",
				CreatedRecordID: recordID,
			})
			createdDelta++
		}

		if err := applyImportRowOutcomes(ctx, tx, tenantID, projectID, importID, outcomes); err != nil {
			return err
		}

		// Defensive guard: if no ready rows were returned while pending rows remain,
		// skip any unresolvable pending rows (e.g. broken parent chain) so the job
		// always terminates cleanly.
		var remainingPending int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM record_import_rows
			WHERE tenant_id = $1 AND project_id = $2 AND import_id = $3::uuid AND execution_status = 'pending'`,
			tenantID, projectID, importID).Scan(&remainingPending); err != nil {
			return err
		}
		if len(batch) == 0 && remainingPending > 0 {
			res, err := tx.ExecContext(ctx, `UPDATE record_import_rows
				SET execution_status = 'skipped',
					error_code = 'parent_row_failed',
					error_column = $4,
					error_message = '引用的父工作项未能创建，当前行已跳过',
					processed_at = clock_timestamp()
				WHERE tenant_id = $1 AND project_id = $2 AND import_id = $3::uuid AND execution_status = 'pending'`,
				tenantID, projectID, importID, importColParent)
			if err != nil {
				return err
			}
			extraSkipped, err := res.RowsAffected()
			if err != nil {
				return err
			}
			skippedDelta += int(extraSkipped)
			remainingPending = 0
		}

		newCreated := lockedRow.session.CreatedRows + createdDelta
		newFailed := lockedRow.session.FailedRows + failedDelta
		newSkipped := lockedRow.session.SkippedRows + skippedDelta

		if remainingPending == 0 {
			finalStatus := RecordImportStatusSucceeded
			if newCreated == 0 && (newFailed > 0 || newSkipped > 0) {
				finalStatus = RecordImportStatusFailed
			} else if newFailed > 0 || newSkipped > 0 {
				finalStatus = RecordImportStatusPartiallySucceeded
			}
			if _, err := tx.ExecContext(ctx, `UPDATE record_import_sessions
				SET status = $4,
					created_rows = $5,
					failed_rows = $6,
					skipped_rows = $7,
					finished_at = clock_timestamp(),
					updated_at = GREATEST(updated_at, clock_timestamp())
				WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid`,
				tenantID, projectID, importID, finalStatus, newCreated, newFailed, newSkipped); err != nil {
				return err
			}
			completed := lockedRow.session
			completed.Status = finalStatus
			completed.CreatedRows = newCreated
			completed.FailedRows = newFailed
			completed.SkippedRows = newSkipped
			if err := appendRecordImportCompletedEvent(ctx, tx, actor, projectID, completed); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE record_import_sessions
				SET created_rows = $4,
					failed_rows = $5,
					skipped_rows = $6,
					updated_at = GREATEST(updated_at, clock_timestamp())
				WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid`,
				tenantID, projectID, importID, newCreated, newFailed, newSkipped); err != nil {
				return err
			}
		}
		return nil
	})
	return worked, err
}

func (s *Store) writeRecordImportBatchProjects(ctx context.Context, tenantID string, row recordImportSessionRow,
	targets map[string]bool, dateRuleProjects []string,
	fn func(tx *sql.Tx, actor Principal, configRevision int64, targetsLocked, dateRuleProjectsLocked bool, lockAcquiredAt time.Time) error,
) error {
	projectID := row.session.ProjectID
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()

	actor := row.principalForTx(tenantID, tx)
	if err := lockTenantDirectory(ctx, tx, tenantID, false); err != nil {
		return err
	}

	var lockAcquiredAt time.Time
	targetsLocked, dateRulesLocked := true, true
	if len(targets) > 0 || len(dateRuleProjects) > 0 {
		projects, identity, member := crossSpaceAccessibleProjects(actor)
		allProjects := maps.Clone(targets)
		if allProjects == nil {
			allProjects = make(map[string]bool)
		}
		for _, peer := range dateRuleProjects {
			allProjects[peer] = true
		}
		ids := append(slices.Collect(maps.Keys(allProjects)), projectID)
		locked, err := queryRows(ctx, tx, func(r scanner) (string, error) {
			var id string
			err := r.Scan(&id)
			return id, err
		}, `WITH `+projects+` SELECT p.id FROM projects p JOIN accessible_projects peer ON peer.id = p.id
			WHERE p.tenant_id = $1 AND p.id = ANY($3::text[]) AND (peer.editor OR p.id = $4) AND p.deleted_at IS NULL
			AND (`+member+` = '' OR EXISTS (SELECT 1 FROM tenant_members m WHERE m.tenant_id = $1 AND m.id = `+member+` AND m.disabled_at IS NULL))
			ORDER BY p.id COLLATE "C" FOR UPDATE OF p`, tenantID, identity, ids, projectID)
		if err != nil {
			return err
		}
		lockAcquiredAt = time.Now()
		for peer := range targets {
			targetsLocked = targetsLocked && slices.Contains(locked, peer)
		}
		for _, peer := range dateRuleProjects {
			dateRulesLocked = dateRulesLocked && slices.Contains(locked, peer)
		}
	}

	revision, err := projectRevisionForScope(ctx, tx, actor, projectID, ApplicationScopeWorkItemsWrite, true)
	if err != nil {
		return err
	}
	if lockAcquiredAt.IsZero() {
		lockAcquiredAt = time.Now()
	}
	if revision == 0 {
		return conflict("project_unpublished", "项目配置尚未发布")
	}
	if err := fn(tx, actor, revision, targetsLocked, dateRulesLocked, lockAcquiredAt); err != nil {
		return err
	}
	return tx.Commit()
}

func lockRecordImportSessionSkipLocked(ctx context.Context, tx *sql.Tx, tenantID, projectID, importID string) (recordImportSessionRow, error) {
	query := `SELECT ` + recordImportSessionColumns + `
		FROM record_import_sessions
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid AND expires_at > clock_timestamp()
		FOR UPDATE SKIP LOCKED`
	return scanRecordImportSessionRow(tx.QueryRowContext(ctx, query, tenantID, projectID, importID))
}

func executeSingleImportRow(ctx context.Context, tx *sql.Tx, access recordAccess, actor Principal,
	projectID, importID string, configRevision int64,
	source recordImportSource, schema recordImportSchemaContext, columns []RecordImportColumn, members recordImportMemberDirectory,
	selfHierarchyRel *Relation, item queuedImportRow,
	dateRules createRecordDateRulePlan, targetsLocked, dateRuleProjectsLocked bool,
) (string, string, error) {
	parsed := source.ParseRow(schema, columns, members, item.rowNumber, item.rawCells)
	if len(parsed.errors) > 0 {
		first := parsed.errors[0]
		return "", first.Column, &Error{Code: first.Code, Message: first.Message, Status: 400}
	}
	parsed.input.importID = importID

	// Resolve parent reference (either #rowNumber from an earlier batch or an existing record ID).
	if item.parentRowNumber.Valid && item.parentRecordID != "" {
		if schema.kind.IsTask {
			parsed.input.OwnerID = item.parentRecordID
		} else if selfHierarchyRel != nil {
			parsed.input.InitialLinks = append(parsed.input.InitialLinks, CreateRecordInitialLink{
				RelationID: selfHierarchyRel.ID,
				Direction:  "reverse",
				RecordID:   item.parentRecordID,
			})
		} else {
			return "", importColParent, invalid("invalid_hierarchy_parent_type", "当前工作项类型未配置同类型父子层级关系，无法通过 #行号 引用同文件行")
		}
	} else if parsed.parentRecordID != "" && !schema.kind.IsTask {
		if err := access.requireRecordVisibility(ctx, parsed.parentRecordID, true); err != nil {
			return "", importColParent, err
		}
		parentRec, err := findRecord(ctx, tx, actor.TenantID, projectID, parsed.parentRecordID)
		if err != nil {
			return "", importColParent, err
		}
		var matched *Relation
		for i := range schema.hierarchyRelations {
			if schema.hierarchyRelations[i].SourceTypeID == parentRec.TypeID {
				relCopy := schema.hierarchyRelations[i]
				matched = &relCopy
				break
			}
		}
		if matched == nil {
			return "", importColParent, invalid("invalid_hierarchy_parent_type", "父工作项类型不符合当前类型的层级关系配置")
		}
		parsed.input.InitialLinks = append(parsed.input.InitialLinks, CreateRecordInitialLink{
			RelationID: matched.ID,
			Direction:  "reverse",
			RecordID:   parentRec.ID,
		})
	}

	normalized, err := normalizeCreateRecordInput(actor, projectID, parsed.input)
	if err != nil {
		return "", mapPrepareErrorColumn(err), err
	}
	if len(normalized.CrossSpaceFieldValues) > 0 && !targetsLocked {
		return "", "", crossSpaceLinkUnavailable()
	}

	created, _, err := createRecordWithPipelineInTransaction(
		ctx, tx, access, actor, projectID, configRevision,
		normalized, dateRules, dateRuleProjectsLocked,
	)
	if err != nil {
		return "", mapPrepareErrorColumn(err), err
	}
	return created.ID, "", nil
}

func firstPreviewRowError(errs []RecordImportRowError) (code, col, msg string) {
	if len(errs) == 0 {
		return "invalid_import_row", "", "预览校验未通过"
	}
	return errs[0].Code, errs[0].Column, errs[0].Message
}

func appendRecordImportCompletedEvent(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, session RecordImportSession) error {
	data := recordImportCompletedEventData{
		ImportID:    session.ID,
		TypeID:      session.TypeID,
		Status:      session.Status,
		TotalRows:   session.TotalRows,
		CreatedRows: session.CreatedRows,
		FailedRows:  session.FailedRows,
		SkippedRows: session.SkippedRows,
	}
	return appendEvent(ctx, tx, actor, projectID, recordImportCompletedEvent, eventResource{
		Type: "record_import",
		ID:   session.ID,
	}, data)
}

func (s *Store) handleRecordImportBatchError(ctx context.Context, tenantID, projectID, importID string, batchErr error) (bool, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return true, errors.Join(batchErr, err)
	}
	defer tx.Rollback()

	var scopeActive bool
	err = tx.QueryRowContext(ctx, `SELECT project_scope_is_active(tenant_id, id) FROM projects
		WHERE tenant_id = $1 AND id = $2 FOR UPDATE`, tenantID, projectID).Scan(&scopeActive)
	if errors.Is(err, sql.ErrNoRows) {
		return true, batchErr
	}
	if err != nil {
		return true, errors.Join(batchErr, err)
	}

	row, loadErr := loadRecordImportSessionRow(ctx, tx, tenantID, projectID, importID, true)
	if loadErr != nil {
		var domain *Error
		if errors.As(loadErr, &domain) && domain.Status == 404 {
			return true, batchErr
		}
		return true, errors.Join(batchErr, loadErr)
	}
	if row.session.Status != RecordImportStatusPending && row.session.Status != RecordImportStatusRunning {
		return true, tx.Commit()
	}

	finishFailed := func(errCode, errMsg string) error {
		res, execErr := tx.ExecContext(ctx, `UPDATE record_import_rows
			SET execution_status = 'skipped',
				error_code = $4,
				error_column = NULL,
				error_message = $5,
				processed_at = clock_timestamp()
			WHERE tenant_id = $1 AND project_id = $2 AND import_id = $3::uuid AND execution_status = 'pending'`,
			tenantID, projectID, importID, errCode, errMsg)
		if execErr != nil {
			return execErr
		}
		skipped, _ := res.RowsAffected()
		finalStatus := RecordImportStatusFailed
		if row.session.CreatedRows > 0 {
			finalStatus = RecordImportStatusPartiallySucceeded
		}
		if _, execErr := tx.ExecContext(ctx, `UPDATE record_import_sessions
			SET status = $4,
				skipped_rows = skipped_rows + $5,
				error_code = $6,
				finished_at = clock_timestamp(),
				updated_at = GREATEST(updated_at, clock_timestamp())
			WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid`,
			tenantID, projectID, importID, finalStatus, skipped, errCode); execErr != nil {
			return execErr
		}
		if scopeActive {
			completed := row.session
			completed.Status = finalStatus
			completed.SkippedRows += int(skipped)
			if err := appendRecordImportCompletedEvent(ctx, tx, row.principalForTx(tenantID, tx), projectID, completed); err != nil {
				return err
			}
		}
		return nil
	}

	var domain *Error
	if errors.As(batchErr, &domain) && domain.Status >= 400 && domain.Status < 500 {
		if err := finishFailed(domain.Code, domain.Message); err != nil {
			return true, errors.Join(batchErr, err)
		}
		return true, tx.Commit()
	}

	// Transient error: increment attempts with exponential backoff, or fail when exhausted.
	var exhausted bool
	if err := tx.QueryRowContext(ctx, `UPDATE record_import_sessions
		SET attempts = attempts + 1,
			available_at = CASE WHEN attempts + 1 >= $4 THEN available_at
				ELSE clock_timestamp() + make_interval(secs => LEAST(300, 1 << LEAST(attempts, 9))) END,
			updated_at = GREATEST(updated_at, clock_timestamp())
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid AND status IN ('pending', 'running')
		RETURNING attempts >= $4`,
		tenantID, projectID, importID, maxRecordImportAttempts).Scan(&exhausted); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return true, batchErr
		}
		return true, errors.Join(batchErr, err)
	}
	if exhausted {
		if err := finishFailed("import_retry_exhausted", "导入任务多次重试失败，已中止"); err != nil {
			return true, errors.Join(batchErr, err)
		}
	}
	return true, errors.Join(batchErr, tx.Commit())
}

// RecordImportErrors exports failed/skipped rows (or preview-invalid rows before apply)
// with the original cells plus an annotation column (__import_error / 错误说明) so the
// downloaded file can be fixed and re-imported directly.
func (s *Store) RecordImportErrors(ctx context.Context, actor Principal, projectID, importID, format string) (RecordImportTemplateResult, error) {
	if automationExecutionForActor(ctx, actor) != nil {
		return RecordImportTemplateResult{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(projectID) {
		return RecordImportTemplateResult{}, missing("project_not_found", "项目不存在或无法访问")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordImportTemplateResult{}, err
	}
	defer tx.Rollback()

	if _, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true); err != nil {
		return RecordImportTemplateResult{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordImportTemplateResult{}, err
	}
	row, err := loadRecordImportSessionRow(ctx, tx, actor.TenantID, projectID, importID, false)
	if err != nil {
		return RecordImportTemplateResult{}, err
	}
	if !access.admin && !sessionActorMatches(actor, row.actorMemberID, row.actorInstallationID) {
		return RecordImportTemplateResult{}, recordImportNotFound()
	}

	normalizedFormat, err := normalizeRecordImportFormat(format, row.session.FileFormat)
	if err != nil {
		return RecordImportTemplateResult{}, err
	}

	headerRow1, headerRow2, errorColIdx := buildImportErrorReportHeaders(row.session)
	useExecutionErrors := row.session.QueuedAt != nil || row.session.Status != RecordImportStatusPending

	type errorReportRow struct {
		rowIndex      int
		rawCells      []string
		previewErrors []RecordImportRowError
		execStatus    string
		errorCode     string
		errorColumn   string
		errorMessage  string
	}

	fetchBatch := func(afterRowIndex int) ([]errorReportRow, error) {
		filter := `preview_valid = false`
		if useExecutionErrors {
			filter = `execution_status IN ('failed', 'skipped')`
		}
		return queryRows(ctx, tx, func(sc scanner) (errorReportRow, error) {
			var item errorReportRow
			var rawCellsJSON, previewErrsJSON []byte
			if err := sc.Scan(&item.rowIndex, &rawCellsJSON, &previewErrsJSON,
				&item.execStatus, &item.errorCode, &item.errorColumn, &item.errorMessage); err != nil {
				return errorReportRow{}, err
			}
			if err := json.Unmarshal(rawCellsJSON, &item.rawCells); err != nil {
				return errorReportRow{}, err
			}
			if len(previewErrsJSON) > 0 {
				if err := json.Unmarshal(previewErrsJSON, &item.previewErrors); err != nil {
					return errorReportRow{}, err
				}
			}
			return item, nil
		}, `SELECT row_index, raw_cells, preview_errors, execution_status,
				COALESCE(error_code, ''), COALESCE(error_column, ''), COALESCE(error_message, '')
			FROM record_import_rows
			WHERE tenant_id = $1 AND project_id = $2 AND import_id = $3::uuid
				AND row_index > $4 AND `+filter+`
			ORDER BY row_index ASC
			LIMIT $5`, actor.TenantID, projectID, importID, afterRowIndex, recordImportReadBatchSize)
	}

	filename := "import-errors-" + row.session.ID + "." + normalizedFormat
	switch normalizedFormat {
	case RecordImportFormatCSV:
		var buf bytes.Buffer
		writer := csv.NewWriter(&buf)
		if err := writer.Write(csvSafeHeaderRow(headerRow1)); err != nil {
			return RecordImportTemplateResult{}, err
		}
		if len(headerRow2) > 0 {
			if err := writer.Write(csvSafeHeaderRow(headerRow2)); err != nil {
				return RecordImportTemplateResult{}, err
			}
		}
		lastIdx := 0
		for {
			batch, err := fetchBatch(lastIdx)
			if err != nil {
				return RecordImportTemplateResult{}, err
			}
			if len(batch) == 0 {
				break
			}
			for _, item := range batch {
				lastIdx = item.rowIndex
				errText := formatImportErrorDescription(useExecutionErrors, item.previewErrors, item.errorColumn, item.errorMessage, item.errorCode)
				outCells := buildImportErrorReportRow(item.rawCells, len(headerRow1), errorColIdx, errText, true)
				if err := writer.Write(outCells); err != nil {
					return RecordImportTemplateResult{}, err
				}
			}
			if len(batch) < recordImportReadBatchSize {
				break
			}
		}
		writer.Flush()
		if err := writer.Error(); err != nil {
			return RecordImportTemplateResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return RecordImportTemplateResult{}, err
		}
		return RecordImportTemplateResult{
			Content:     buf.Bytes(),
			ContentType: RecordImportContentTypeCSV,
			Filename:    filename,
		}, nil

	default:
		file := excelize.NewFile()
		defer func() { _ = file.Close() }()
		if err := file.SetSheetName("Sheet1", recordImportSheetName); err != nil {
			return RecordImportTemplateResult{}, err
		}
		sw, err := file.NewStreamWriter(recordImportSheetName)
		if err != nil {
			return RecordImportTemplateResult{}, err
		}
		rowNum := 1
		writeXLSXRow := func(cells []string) error {
			vals := make([]any, len(cells))
			for i, v := range cells {
				vals[i] = v
			}
			cellRef, err := excelize.CoordinatesToCellName(1, rowNum)
			if err != nil {
				return err
			}
			rowNum++
			return sw.SetRow(cellRef, vals)
		}
		if err := writeXLSXRow(headerRow1); err != nil {
			return RecordImportTemplateResult{}, err
		}
		if len(headerRow2) > 0 {
			if err := writeXLSXRow(headerRow2); err != nil {
				return RecordImportTemplateResult{}, err
			}
		}
		lastIdx := 0
		for {
			batch, err := fetchBatch(lastIdx)
			if err != nil {
				return RecordImportTemplateResult{}, err
			}
			if len(batch) == 0 {
				break
			}
			for _, item := range batch {
				lastIdx = item.rowIndex
				errText := formatImportErrorDescription(useExecutionErrors, item.previewErrors, item.errorColumn, item.errorMessage, item.errorCode)
				outCells := buildImportErrorReportRow(item.rawCells, len(headerRow1), errorColIdx, errText, false)
				if err := writeXLSXRow(outCells); err != nil {
					return RecordImportTemplateResult{}, err
				}
			}
			if len(batch) < recordImportReadBatchSize {
				break
			}
		}
		if err := sw.Flush(); err != nil {
			return RecordImportTemplateResult{}, err
		}
		if err := tx.Commit(); err != nil {
			return RecordImportTemplateResult{}, err
		}
		buf, err := file.WriteToBuffer()
		if err != nil {
			return RecordImportTemplateResult{}, err
		}
		return RecordImportTemplateResult{
			Content:     buf.Bytes(),
			ContentType: RecordImportContentTypeXLSX,
			Filename:    filename,
		}, nil
	}
}

func buildImportErrorReportHeaders(session RecordImportSession) (row1 []string, row2 []string, errorColIdx int) {
	errorColIdx = -1
	row1 = make([]string, len(session.Columns))
	for i, col := range session.Columns {
		header := col.RawHeader
		if session.HeaderMode == "id" && !col.Ignored && col.Status == "matched" && col.Target != "" {
			header = col.Target
		}
		row1[i] = header
		if col.RawHeader == importColError || col.RawHeader == "错误说明" {
			errorColIdx = i
		}
	}
	if session.HeaderRows == 2 {
		row2 = make([]string, len(session.Columns))
		for i, col := range session.Columns {
			label := col.LabelHeader
			if label == "" && col.TargetName != "" {
				label = col.TargetName
			}
			row2[i] = label
		}
	}
	if errorColIdx < 0 {
		errorColIdx = len(row1)
		if session.HeaderMode == "id" {
			row1 = append(row1, importColError)
		} else {
			row1 = append(row1, "错误说明")
		}
		if len(row2) > 0 {
			row2 = append(row2, "错误说明")
		}
	}
	return row1, row2, errorColIdx
}

func csvSafeHeaderRow(row []string) []string {
	out := make([]string, len(row))
	for i, cell := range row {
		out[i] = safeRecordCSVText(cell)
	}
	return out
}

func buildImportErrorReportRow(rawCells []string, width, errorColIdx int, errText string, forCSV bool) []string {
	out := make([]string, width)
	for i := 0; i < len(rawCells) && i < width; i++ {
		if i == errorColIdx {
			continue
		}
		val := rawCells[i]
		if forCSV {
			if _, isNum := canonicalizeImportDecimal(strings.TrimSpace(val)); !isNum {
				val = safeRecordCSVText(val)
			}
		}
		out[i] = val
	}
	if forCSV {
		out[errorColIdx] = safeRecordCSVText(errText)
	} else {
		out[errorColIdx] = errText
	}
	return out
}

func formatImportErrorDescription(useExecutionErrors bool, previewErrors []RecordImportRowError, errCol, errMsg, errCode string) string {
	if !useExecutionErrors && len(previewErrors) > 0 {
		parts := make([]string, 0, len(previewErrors))
		for _, e := range previewErrors {
			if e.Column != "" {
				parts = append(parts, fmt.Sprintf("[%s] %s", e.Column, e.Message))
			} else {
				parts = append(parts, e.Message)
			}
		}
		return strings.Join(parts, "; ")
	}
	if errMsg != "" {
		if errCol != "" {
			return fmt.Sprintf("[%s] %s", errCol, errMsg)
		}
		return errMsg
	}
	if len(previewErrors) > 0 {
		parts := make([]string, 0, len(previewErrors))
		for _, e := range previewErrors {
			if e.Column != "" {
				parts = append(parts, fmt.Sprintf("[%s] %s", e.Column, e.Message))
			} else {
				parts = append(parts, e.Message)
			}
		}
		return strings.Join(parts, "; ")
	}
	return errCode
}
