package importexport

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	importexportbiz "github.com/AsterLabsHQ/aster-server/internal/biz/importexport"
	importexportmodel "github.com/AsterLabsHQ/aster-server/internal/biz/importexport/model"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	importexporttx "github.com/AsterLabsHQ/aster-server/internal/data/tx/importexport"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

type queuedImportRow struct {
	rowNumber        int
	rowIndex         int
	rawCells         []string
	current          *Record
	previewTargetID  string
	previewDigest    string
	previewValid     sql.NullBool
	previewErrors    []importexportbiz.RecordImportRowError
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

var errImportNeedsExclusiveProject = errors.New("import row can write existing work items")

var errImportScopeBusy = errors.New("import concurrency limit reached")

func (row recordImportSessionRow) importActor(tenantID string) (importexportbiz.Actor, error) {
	requestID := row.actorRequestID
	if requestID == "" {
		requestID = "record-import-" + row.session.ID
	}
	var subject authz.Subject
	var err error
	if row.actorInstallationID != "" {
		subject, err = authz.NewInstallationSubject(tenantID, row.actorApplicationID, row.actorInstallationID)
		if err != nil {
			return importexportbiz.Actor{}, errs.Unauthorized("invalid_token", "应用访问令牌无效或已过期")
		}
	} else {
		subject, err = authz.NewMemberSubject(tenantID, row.actorMemberID)
		if err != nil {
			return importexportbiz.Actor{}, missing("project_not_found", "项目不存在或无法访问")
		}
	}
	return importexportbiz.Actor{Subject: subject, RequestID: requestID}, nil
}

func (row recordImportSessionRow) queuedAuthorization() importexporttx.QueuedAuthorization {
	return importexporttx.QueuedAuthorization{
		ImportID: row.session.ID, ProjectID: row.session.ProjectID, Status: row.session.Status,
		MemberID: row.actorMemberID, ApplicationID: row.actorApplicationID, InstallationID: row.actorInstallationID,
		Queued: row.session.QueuedAt != nil, Scopes: row.actorScopes, GrantID: row.actorAuthorizationID,
	}
}

func loadReadyImportRows(ctx context.Context, tx *sql.Tx, tenantID, projectID, importID string, limit int, forUpdate bool) ([]queuedImportRow, error) {
	const query = `SELECT r.row_number, r.row_index, r.raw_cells, r.preview_valid, r.preview_errors,
			COALESCE(r.preview_target_id::text, ''), COALESCE(r.preview_digest, ''),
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
	var rows *sql.Rows
	var err error
	if forUpdate {
		rows, err = tx.QueryContext(ctx, query+` FOR UPDATE OF r`, tenantID, projectID, importID, limit)
	} else {
		rows, err = tx.QueryContext(ctx, query, tenantID, projectID, importID, limit)
	}
	if err != nil {
		return nil, err
	}
	return platformdb.ScanRows(rows, func(s scanner) (queuedImportRow, error) {
		var item queuedImportRow
		var rawCellsJSON, previewErrsJSON []byte
		if err := s.Scan(
			&item.rowNumber, &item.rowIndex, &rawCellsJSON, &item.previewValid, &previewErrsJSON,
			&item.previewTargetID, &item.previewDigest,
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
	})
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

func (s *Service) RunNextRecordImport(ctx context.Context) (bool, error) {
	return s.RunNextRecordImportWithLimits(ctx, recordImportExecuteBatchSize, recordImportBatchTimeBudget)
}

const recordImportQueue = "record_import"

func scanRecordImportKey(row platformdb.RowScanner) (jobs.Key, error) {
	key := jobs.Key{Queue: recordImportQueue}
	err := row.Scan(&key.TenantID, &key.ScopeID, &key.ID)
	return key, err
}

func (s *Service) RunNextRecordImportWithLimits(ctx context.Context, batchSize int, timeBudget time.Duration) (bool, error) {
	ctx = s.collaborators.Execution.BindNotificationWriter(ctx)
	if batchSize <= 0 {
		batchSize = recordImportExecuteBatchSize
	}
	rows, err := s.tx.DB().QueryContext(ctx, `SELECT i.tenant_id, i.project_id, i.id::text
		FROM record_import_sessions i
		JOIN active_projects project ON (project.tenant_id,project.id)=(i.tenant_id,i.project_id)
		WHERE i.queued_at IS NOT NULL AND i.status IN ('pending','running')
			AND i.expires_at > statement_timestamp() AND i.available_at <= statement_timestamp()
			AND (i.status='running' OR (SELECT count(*) FILTER (WHERE s.project_id=i.project_id) < $2 AND count(*) < $3
				FROM record_import_sessions s WHERE s.tenant_id=i.tenant_id AND s.status='running'
				AND `+recordImportLiveSessionSQL+`))
			AND NOT EXISTS (
				SELECT 1 FROM background_job_leases lease
				WHERE (lease.queue_kind,lease.tenant_id,lease.scope_id,lease.job_key) = ($1,i.tenant_id,i.project_id,i.id::text)
				AND (lease.blocked_at IS NOT NULL OR lease.available_at > statement_timestamp() OR lease.leased_until > statement_timestamp())
			)
		ORDER BY i.available_at ASC, i.created_at ASC, i.id ASC
		LIMIT 16`, recordImportQueue, maxConcurrentImportsPerProject, maxConcurrentImportsPerTenant)
	if err != nil {
		return false, err
	}
	candidates, err := platformdb.ScanRows(rows, scanRecordImportKey)
	if err != nil {
		return false, err
	}
	store := jobs.NewStore(s.tx.DB(), jobs.Policy{MaxAttempts: maxRecordImportAttempts, RetryBase: time.Second, RetryLimit: 5 * time.Minute})
	for _, key := range candidates {
		lease, err := s.claimRecordImport(ctx, store, key)
		if err != nil {
			return false, err
		}
		if lease == nil {
			continue
		}
		worked, err := s.runClaimedRecordImport(ctx, store, lease, key, batchSize, timeBudget)
		if worked || err != nil {
			return worked, err
		}
	}
	return false, nil
}

// Discovery is only a hint. Lock the immutable session generation before the
// lease so a stale candidate cannot recreate it after cancellation or expiry.
func (s *Service) claimRecordImport(ctx context.Context, store *jobs.Store, key jobs.Key) (*jobs.Lease, error) {
	ctx, cancel := jobrunner.AdmissionContext(ctx)
	defer cancel()
	return inTransaction(ctx, s.tx, nil, func(tx *sql.Tx) (*jobs.Lease, error) {
		err := tx.QueryRowContext(ctx, `SELECT s.id::text FROM record_import_sessions s
			WHERE (s.tenant_id,s.project_id,s.id)=($1,$2,$3::uuid)
				AND s.queued_at IS NOT NULL AND s.status IN ('pending','running')
				AND s.available_at <= clock_timestamp() AND `+recordImportActiveScopeSQL+`
			FOR UPDATE OF s SKIP LOCKED`, key.TenantID, key.ScopeID, key.ID).Scan(&key.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil, nil
		}
		if err != nil {
			return nil, err
		}
		return store.ClaimTx(ctx, tx, key, time.Time{})
	})
}

func (s *Service) runClaimedRecordImport(ctx context.Context, store *jobs.Store, lease *jobs.Lease, key jobs.Key,
	batchSize int, timeBudget time.Duration,
) (bool, error) {
	ctx, stop := store.KeepAlive(ctx, lease)
	defer func() {
		stop()
		_ = store.Release(ctx, lease)
	}()
	tenantID, projectID, importID := key.TenantID, key.ScopeID, key.ID

	// Step 2: Read-only pre-flight to load session metadata and discover any
	// peer projects (cross-space field targets / cross-project date rules) that
	// must be locked together with the anchor project in canonical order.
	sessionRow, peerTargets, dateRulePlans, preflightErr := s.preflightRecordImportBatch(ctx, tenantID, projectID, importID, batchSize)
	if preflightErr != nil {
		if errors.Is(preflightErr, sql.ErrNoRows) {
			return false, nil
		}
		return s.handleRecordImportBatchError(ctx, store, lease, tenantID, projectID, importID, preflightErr)
	}

	dateRuleProjectSet := make(map[string]bool)
	for _, plan := range dateRulePlans {
		if plan == nil {
			continue
		}
		for _, peer := range plan.ProjectIDs() {
			dateRuleProjectSet[peer] = true
		}
	}
	dateRuleProjects := slices.Sorted(maps.Keys(dateRuleProjectSet))

	// Step 3: Execute one atomic batch transaction (up to batchSize rows or timeBudget).
	worked, batchErr := s.executeRecordImportBatch(ctx, store, lease, tenantID, sessionRow, peerTargets, dateRuleProjects, dateRulePlans, batchSize, timeBudget)
	if batchErr != nil {
		return s.handleRecordImportBatchError(ctx, store, lease, tenantID, projectID, importID, batchErr)
	}
	return worked, nil
}

func (s *Service) preflightRecordImportBatch(ctx context.Context, tenantID, projectID, importID string, batchSize int) (
	recordImportSessionRow, map[string]bool, map[int]importexportmodel.DateRulePlan, error,
) {
	var (
		row           recordImportSessionRow
		peerTargets   map[string]bool
		dateRulePlans map[int]importexportmodel.DateRulePlan
	)
	execution := s.collaborators.Execution
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		var err error
		row, err = loadRecordImportSessionRow(ctx, tx, tenantID, projectID, importID, false)
		if err != nil {
			var domain *Error
			if errors.As(err, &domain) && domain.Status == 404 {
				return sql.ErrNoRows
			}
			return err
		}
		if row.session.QueuedAt == nil || (row.session.Status != RecordImportStatusPending && row.session.Status != RecordImportStatusRunning) {
			return sql.ErrNoRows
		}
		actor, err := row.importActor(tenantID)
		if err != nil {
			return err
		}
		if actor.IsApplication() {
			ctx, err = execution.BindApplicationDiscovery(ctx, tx, actor, row.queuedAuthorization())
			if err != nil {
				return err
			}
		}
		revision, err := s.collaborators.AuthorizeRecordForm(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if revision == 0 {
			return conflict("project_unpublished", "项目配置尚未发布")
		}
		access, err := s.collaborators.LoadAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if row.session.Mode == importexportbiz.RecordImportModeUpdate {
			return nil
		}
		schema, err := s.loadRecordImportSchemaContext(ctx, actor, access, revision, row.session.Mode, row.session.TypeID)
		if err != nil {
			return err
		}
		source, err := resolveRecordImportSource(row.session.SourceFormat)
		if err != nil {
			return err
		}
		schema.date1904 = row.session.Date1904
		columns := source.EvaluateMappings(schema, row.session.Columns)
		peerTargets = make(map[string]bool)
		for _, col := range columns {
			if col.Ignored || col.Status != "matched" || col.Target == "" {
				continue
			}
			if target, ok := schema.byID[col.Target]; ok && target.Category == "cross_space_field" && target.CrossSpacePeerProjectID != "" {
				peerTargets[target.CrossSpacePeerProjectID] = true
			}
		}
		hasDateRules, err := execution.HasDateRuleDefaults(ctx, tx, actor, projectID)
		if err != nil || !hasDateRules {
			return err
		}
		readyRows, err := loadReadyImportRows(ctx, tx, tenantID, projectID, importID, batchSize, false)
		if err != nil {
			return err
		}
		members, err := s.loadRecordImportMemberDirectory(ctx, tx, tenantID, projectID)
		if err != nil {
			return err
		}
		planDateRules, err := execution.PrepareDateRulePlanner(ctx, tx, actor, projectID, revision, row.session.TypeID)
		if err != nil {
			return err
		}
		dateRulePlans = make(map[int]importexportmodel.DateRulePlan, len(readyRows))
		for _, item := range readyRows {
			// A nil plan is a prepared result. A missing entry means this replica
			// never saw the row in its discovery snapshot.
			dateRulePlans[item.rowNumber] = nil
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
			dateRulePlans[item.rowNumber] = planDateRules(ctx, parsed.input)
		}
		return nil
	})
	return row, peerTargets, dateRulePlans, err
}

func (s *Service) executeRecordImportBatch(ctx context.Context, store *jobs.Store, lease *jobs.Lease, tenantID string, sessionRow recordImportSessionRow,
	peerTargets map[string]bool, dateRuleProjects []string, dateRulePlans map[int]importexportmodel.DateRulePlan,
	batchSize int, timeBudget time.Duration,
) (bool, error) {
	projectID := sessionRow.session.ProjectID
	importID := sessionRow.session.ID
	var worked bool
	isUpdate := sessionRow.session.Mode == importexportbiz.RecordImportModeUpdate
	sharedProjectLock := !isUpdate && len(peerTargets) == 0 && dateRulePlans == nil

	run := func(
		ctx context.Context, tx *sql.Tx, actor importexportbiz.Actor, lockedRow recordImportSessionRow, configRevision int64,
		lockedProjects map[string]bool, lockAcquiredAt time.Time,
	) error {
		execution := s.collaborators.Execution
		if err := execution.RequireApplicationExecutionSession(ctx, importID); err != nil {
			return err
		}
		if isUpdate && (lockedRow.applyConfigRevision == nil || *lockedRow.applyConfigRevision != configRevision) {
			return importRowChanged()
		}
		if !isUpdate && dateRulePlans == nil {
			hasDateRules, err := execution.HasDateRuleDefaults(ctx, tx, actor, projectID)
			if err != nil || hasDateRules {
				// Defaults were enabled between discovery and the project lock.
				// Their source projects must be discovered before taking locks.
				return err
			}
		}
		if lockedRow.session.Status == RecordImportStatusPending {
			var projectRunning, tenantRunning int
			if err := tx.QueryRowContext(ctx, `SELECT
					COUNT(*) FILTER (WHERE s.project_id = $2),
					COUNT(*)
				FROM record_import_sessions s
				WHERE s.tenant_id = $1 AND s.status = 'running' AND s.id <> $3::uuid AND `+recordImportLiveSessionSQL,
				tenantID, projectID, importID).Scan(&projectRunning, &tenantRunning); err != nil {
				return err
			}
			if projectRunning >= maxConcurrentImportsPerProject || tenantRunning >= maxConcurrentImportsPerTenant {
				return errImportScopeBusy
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
		access, err := execution.LoadWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := checkImportTypeAccess(ctx, access.ProjectAccess, lockedRow.session.Mode, lockedRow.session.TypeID); err != nil {
			return err
		}
		schema, err := s.loadRecordImportSchemaContext(ctx, actor, access.ProjectAccess, configRevision, lockedRow.session.Mode, lockedRow.session.TypeID)
		if err != nil {
			return err
		}
		source, err := resolveRecordImportSource(lockedRow.session.SourceFormat)
		if err != nil {
			return err
		}
		schema.date1904 = lockedRow.session.Date1904
		schema.csv = lockedRow.session.FileFormat == importexportbiz.RecordImportFormatCSV
		columns := source.EvaluateMappings(schema, lockedRow.session.Columns)
		if !recordImportMappingsWritable(lockedRow.session.Mode, columns) {
			return conflict("record_import_mapping_unavailable", "导入列映射已不可用，请重新预览后再提交")
		}
		idCol, _ := findUpdateIdentifierColumn(columns)
		if sharedProjectLock {
			for _, col := range columns {
				if col.Ignored || col.Status != "matched" {
					continue
				}
				category := schema.byID[col.Target].Category
				if col.Target == importexportbiz.ImportColParent || category == "relation" || category == "cross_space_field" {
					return errImportNeedsExclusiveProject
				}
			}
			allowed, err := execution.AllowsSharedCreation(ctx, tx, actor, projectID, configRevision, lockedRow.session.TypeID)
			if err != nil {
				return err
			}
			if !allowed {
				return errImportNeedsExclusiveProject
			}
		}
		members, err := s.loadRecordImportMemberDirectory(ctx, tx, tenantID, projectID)
		if err != nil {
			return err
		}
		selfHierarchyRel := schema.selfHierarchyRelation()

		batch, err := loadReadyImportRows(ctx, tx, tenantID, projectID, importID, batchSize, true)
		if err != nil {
			return err
		}

		var targets importexportmodel.UpdateBatch
		if isUpdate && len(batch) > 0 {
			targets, err = loadImportUpdateBatch(ctx, access.ProjectAccess, idCol, members, batch)
			if err != nil {
				return err
			}
		}
		outcomes := make([]importRowOutcome, 0, len(batch))
		var createdDelta, updatedDelta, unchangedDelta, failedDelta, skippedDelta int

		for i, item := range batch {
			// Enforce the lock-hold time budget while always processing at least
			// one row per batch to guarantee forward progress.
			if i > 0 && time.Since(lockAcquiredAt) >= timeBudget {
				break
			}
			datePlan, prepared := dateRulePlans[item.rowNumber]
			if dateRulePlans != nil && !prepared {
				// A peer completed rows after our read-only discovery. Leave the
				// newly eligible suffix for another discovery under a fresh snapshot.
				break
			}
			// Case 1: #rowNumber parent failed or was skipped -> skip child with reason.
			if item.parentRowNumber.Valid && item.parentExecStatus != "created" {
				outcomes = append(outcomes, importRowOutcome{
					RowNumber:       item.rowNumber,
					ExecutionStatus: "skipped",
					ErrorCode:       "parent_row_failed",
					ErrorColumn:     importexportbiz.ImportColParent,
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

			outcome := importRowOutcome{RowNumber: item.rowNumber}
			err := platformdb.WithSavepoint(ctx, tx, func() error {
				var rowErr error
				if isUpdate {
					var changed bool
					changed, outcome.ErrorColumn, rowErr = executeSingleUpdateImportRow(
						ctx, targets, importID, configRevision, source, schema, columns, members, idCol.Target, item,
					)
					outcome.ExecutionStatus = "unchanged"
					if changed {
						outcome.ExecutionStatus = "updated"
					}
				} else {
					outcome.CreatedRecordID, outcome.ErrorColumn, rowErr = executeSingleImportRow(
						ctx, access, importID, configRevision, source, schema, columns, members, selfHierarchyRel,
						item, datePlan, lockedProjects,
					)
					outcome.ExecutionStatus = "created"
				}
				if rowErr == nil {
					return nil
				}
				var domain *Error
				if !errors.As(rowErr, &domain) || domain.Status < 400 || domain.Status >= 500 {
					return rowErr
				}
				outcome.ExecutionStatus = "failed"
				if domain.Code == "import_row_changed" {
					outcome.ExecutionStatus = "skipped"
				}
				outcome.ErrorCode, outcome.ErrorMessage = domain.Code, domain.Message
				// Only savepoint failures should escape to batch settlement.
				return platformdb.ErrRollbackSavepoint
			})
			if err != nil {
				return err
			}
			outcomes = append(outcomes, outcome)
			switch outcome.ExecutionStatus {
			case "updated":
				updatedDelta++
			case "unchanged":
				unchangedDelta++
			case "created":
				createdDelta++
			case "skipped":
				skippedDelta++
			case "failed":
				failedDelta++
			}
		}

		if len(batch) != 0 && len(outcomes) == 0 {
			worked = false
			return nil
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
				tenantID, projectID, importID, importexportbiz.ImportColParent)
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
		newUpdated := lockedRow.session.UpdatedRows + updatedDelta
		newUnchanged := lockedRow.session.UnchangedRows + unchangedDelta
		newFailed := lockedRow.session.FailedRows + failedDelta
		newSkipped := lockedRow.session.SkippedRows + skippedDelta

		if remainingPending == 0 {
			finalStatus := RecordImportStatusSucceeded
			succeeded := newCreated + newUpdated + newUnchanged
			if succeeded == 0 && (newFailed > 0 || newSkipped > 0) {
				finalStatus = RecordImportStatusFailed
			} else if newFailed > 0 || newSkipped > 0 {
				finalStatus = RecordImportStatusPartiallySucceeded
			}
			if _, err := tx.ExecContext(ctx, `UPDATE record_import_sessions
				SET status = $4,
					created_rows = $5,
					updated_rows = $6,
					unchanged_rows = $7,
					failed_rows = $8,
					skipped_rows = $9,
					finished_at = clock_timestamp(),
					updated_at = GREATEST(updated_at, clock_timestamp())
				WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid`,
				tenantID, projectID, importID, finalStatus, newCreated, newUpdated, newUnchanged, newFailed, newSkipped); err != nil {
				return err
			}
			completed := lockedRow.session
			completed.Status = finalStatus
			completed.CreatedRows = newCreated
			completed.UpdatedRows = newUpdated
			completed.UnchangedRows = newUnchanged
			completed.FailedRows = newFailed
			completed.SkippedRows = newSkipped
			if err := s.appendRecordImportCompletedEvent(ctx, tx, actor, projectID, completed); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE record_import_sessions
				SET created_rows = $4,
					updated_rows = $5,
					unchanged_rows = $6,
					failed_rows = $7,
					skipped_rows = $8,
					attempts = 0,
					available_at = clock_timestamp(),
					updated_at = GREATEST(updated_at, clock_timestamp())
				WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid`,
				tenantID, projectID, importID, newCreated, newUpdated, newUnchanged, newFailed, newSkipped); err != nil {
				return err
			}
		}
		return store.Complete(ctx, tx, lease)
	}
	err := s.writeRecordImportBatchProjects(ctx, tenantID, sessionRow, peerTargets, dateRuleProjects, sharedProjectLock, run)
	if errors.Is(err, errImportNeedsExclusiveProject) && sharedProjectLock {
		// Roll back before reacquiring the ordered project locks in write mode.
		worked, sharedProjectLock = false, false
		err = s.writeRecordImportBatchProjects(ctx, tenantID, sessionRow, peerTargets, dateRuleProjects, sharedProjectLock, run)
	}
	if errors.Is(err, errImportScopeBusy) || errors.Is(err, jobs.ErrLeaseLost) {
		return false, nil
	}
	return worked, err
}

func (s *Service) writeRecordImportBatchProjects(ctx context.Context, tenantID string, row recordImportSessionRow,
	targets map[string]bool, dateRuleProjects []string, sharedProjectLock bool,
	run func(context.Context, *sql.Tx, importexportbiz.Actor, recordImportSessionRow, int64, map[string]bool, time.Time) error,
) error {
	projectID := row.session.ProjectID
	execution := s.collaborators.Execution
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		actor, err := row.importActor(tenantID)
		if err != nil {
			return err
		}
		if err := execution.LockTenantDirectory(ctx, tx, tenantID); err != nil {
			return err
		}
		if row.session.Status == RecordImportStatusPending {
			if err := lockRecordImportAdmission(ctx, tx, tenantID); err != nil {
				return err
			}
		}
		if !actor.IsApplication() {
			if err := execution.LockDateRuleMember(ctx, tx, actor); err != nil {
				return err
			}
		}
		lockedProjects, err := execution.LockCreationProjects(ctx, tx, actor, projectID, targets, dateRuleProjects, sharedProjectLock)
		if err != nil {
			return err
		}
		if !lockedProjects[projectID] {
			return missing("project_not_found", "项目不存在或无法访问")
		}
		lockAcquiredAt := time.Now()

		var revision int64
		var proof importexporttx.LockedInstallation
		projectWriteRevision := execution.ProjectWriteRevision
		if sharedProjectLock {
			projectWriteRevision = execution.SharedProjectWriteRevision
		}
		if actor.IsApplication() {
			// Keep the existing project -> installation -> session lock order.
			proof, err = execution.LockApplicationInstallation(ctx, tx, actor)
		} else {
			revision, err = projectWriteRevision(ctx, tx, actor, projectID)
		}
		if err != nil {
			return err
		}
		lockedRow, err := lockRecordImportSessionSkipLocked(ctx, tx, tenantID, projectID, row.session.ID)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if lockedRow.actorMemberID != row.actorMemberID || lockedRow.actorApplicationID != row.actorApplicationID ||
			lockedRow.actorInstallationID != row.actorInstallationID {
			return recordImportNotFound()
		}
		if actor.IsApplication() {
			ctx, err = proof(ctx, tx, lockedRow.queuedAuthorization(), lockedProjects)
			if err != nil {
				return err
			}
			revision, err = projectWriteRevision(ctx, tx, actor, projectID)
			if err != nil {
				return err
			}
		}
		if revision == 0 {
			return conflict("project_unpublished", "项目配置尚未发布")
		}
		return run(ctx, tx, actor, lockedRow, revision, lockedProjects, lockAcquiredAt)
	})
}

func lockRecordImportSessionSkipLocked(ctx context.Context, tx *sql.Tx, tenantID, projectID, importID string) (recordImportSessionRow, error) {
	query := `SELECT ` + recordImportSessionColumns + `
		FROM record_import_sessions
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid
			AND queued_at IS NOT NULL AND status IN ('pending', 'running')
			AND available_at <= clock_timestamp() AND expires_at > clock_timestamp()
		FOR UPDATE SKIP LOCKED`
	return scanRecordImportSessionRow(tx.QueryRowContext(ctx, query, tenantID, projectID, importID))
}

func executeSingleImportRow(ctx context.Context, access importexportmodel.WriteProjectAccess,
	importID string, configRevision int64,
	source recordImportSource, schema recordImportSchemaContext, columns []importexportbiz.RecordImportColumn, members recordImportMemberDirectory,
	selfHierarchyRel *Relation, item queuedImportRow,
	dateRules importexportmodel.DateRulePlan, lockedProjects map[string]bool,
) (string, string, error) {
	parsed := source.ParseRow(schema, columns, members, item.rowNumber, item.rawCells)
	if len(parsed.errors) > 0 {
		first := parsed.errors[0]
		return "", first.Column, &Error{Code: first.Code, Message: first.Message, Status: 400}
	}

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
			return "", importexportbiz.ImportColParent, invalid("invalid_hierarchy_parent_type", "当前工作项类型未配置同类型父子层级关系，无法通过 #行号 引用同文件行")
		}
	} else if parsed.parentRecordID != "" && !schema.kind.IsTask {
		parentRec, err := access.VisibleRecord(ctx, parsed.parentRecordID)
		if err != nil {
			return "", importexportbiz.ImportColParent, err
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
			return "", importexportbiz.ImportColParent, invalid("invalid_hierarchy_parent_type", "父工作项类型不符合当前类型的层级关系配置")
		}
		parsed.input.InitialLinks = append(parsed.input.InitialLinks, CreateRecordInitialLink{
			RelationID: matched.ID,
			Direction:  "reverse",
			RecordID:   parentRec.ID,
		})
	}

	recordID, err := access.CreateRecord(ctx, configRevision, importID, parsed.input, dateRules, lockedProjects)
	if err != nil {
		return "", mapPrepareErrorColumn(err), err
	}
	return recordID, "", nil
}

func importRowChanged() *Error {
	return conflict("import_row_changed", "工作项或导入内容已变化，请重新预览后再执行导入")
}

func executeSingleUpdateImportRow(ctx context.Context, targets importexportmodel.UpdateBatch,
	importID string, configRevision int64,
	source recordImportSource, schema recordImportSchemaContext, columns []importexportbiz.RecordImportColumn, members recordImportMemberDirectory,
	idCol string, item queuedImportRow,
) (bool, string, error) {
	if item.current == nil {
		return false, idCol, invisibleRecord()
	}
	if !item.previewValid.Valid || item.previewDigest == "" || item.current.ID != item.previewTargetID {
		return false, idCol, importRowChanged()
	}
	schema.current = item.current
	parsed := source.ParseRow(schema, columns, members, item.rowNumber, item.rawCells)
	if len(parsed.errors) > 0 {
		// A previously valid login or option may no longer resolve.
		return false, parsed.errors[0].Column, importRowChanged()
	}
	parsed.updateInput.RecordID = item.current.ID
	prepared, err := targets.PrepareUpdate(ctx, configRevision, parsed.updateInput)
	if err != nil {
		return false, mapUpdateErrorColumn(err, idCol), err
	}
	if prepared.Digest != item.previewDigest || prepared.RecordID != item.previewTargetID {
		return false, idCol, importRowChanged()
	}
	if !prepared.Changed {
		return false, "", nil
	}
	res, err := targets.UpdateRecord(ctx, configRevision, importID, parsed.updateInput)
	if err != nil {
		return false, mapUpdateErrorColumn(err, idCol), err
	}
	return res.Changed, "", nil
}

func firstPreviewRowError(errs []importexportbiz.RecordImportRowError) (code, col, msg string) {
	if len(errs) == 0 {
		return "invalid_import_row", "", "预览校验未通过"
	}
	return errs[0].Code, errs[0].Column, errs[0].Message
}

func (s *Service) appendRecordImportCompletedEvent(ctx context.Context, tx *sql.Tx, actor importexportbiz.Actor, projectID string, session importexportbiz.RecordImportSession) error {
	completion := importexportmodel.Completion{
		ImportID: session.ID, TypeID: session.TypeID, Status: session.Status, TotalRows: session.TotalRows,
		CreatedRows: session.CreatedRows, FailedRows: session.FailedRows, SkippedRows: session.SkippedRows,
	}
	// Keep create-mode completion events byte-for-byte identical to the 7-field legacy payload.
	if session.Mode == importexportbiz.RecordImportModeUpdate {
		updated, unchanged := session.UpdatedRows, session.UnchangedRows
		completion.Mode = session.Mode
		completion.UpdatedRows = &updated
		completion.UnchangedRows = &unchanged
	}
	return s.collaborators.Execution.AppendCompleted(ctx, tx, actor, projectID, completion)
}

func (s *Service) handleRecordImportBatchError(ctx context.Context, store *jobs.Store, lease *jobs.Lease,
	tenantID, projectID, importID string, batchErr error,
) (bool, error) {
	if errors.Is(batchErr, jobs.ErrLeaseLost) {
		return false, nil
	}
	ctx, cancel := jobrunner.SettlementContext(ctx)
	defer cancel()
	var domain *Error
	domainFailure := errors.As(batchErr, &domain) && domain.Status >= 400 && domain.Status < 500
	reportOriginalError := true
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		var scopeActive bool
		if domainFailure {
			var err error
			scopeActive, err = s.collaborators.Execution.LockBatchErrorProjectScope(ctx, tx, tenantID, projectID)
			if errors.Is(err, sql.ErrNoRows) {
				reportOriginalError = false
				return batchErr
			}
			if err != nil {
				return err
			}
		} else if store.IsFinalAttempt(lease) {
			// Only terminal results emit project events. Give the canceled
			// batch a bounded wait to release its project lock during rollback.
			var err error
			scopeActive, err = s.lockRecordImportSettlementProject(ctx, tx, tenantID, projectID)
			if err != nil {
				return err
			}
		}
		row, loadErr := loadRecordImportSessionRow(ctx, tx, tenantID, projectID, importID, true)
		if loadErr != nil {
			var domain *Error
			if errors.As(loadErr, &domain) && domain.Status == 404 {
				reportOriginalError = false
				return batchErr
			}
			return loadErr
		}
		if row.session.Status != RecordImportStatusPending && row.session.Status != RecordImportStatusRunning {
			reportOriginalError = false
			return nil
		}
		if domainFailure {
			if err := s.finishRecordImportFailedTx(ctx, tx, tenantID, row, scopeActive, domain.Code, domain.Message, false); err != nil {
				return err
			}
			reportOriginalError = false
			return store.Complete(ctx, tx, lease)
		}

		failure, err := store.FailTx(ctx, tx, lease, "record_import_batch_error")
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE record_import_sessions
			SET attempts = $4, available_at = COALESCE($5::timestamptz,available_at),
				updated_at = GREATEST(updated_at, clock_timestamp())
			WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid`,
			tenantID, projectID, importID, failure.Attempt, failure.NextAttemptAt); err != nil {
			return err
		}
		if failure.Blocked {
			return s.finishRecordImportFailedTx(ctx, tx, tenantID, row, scopeActive, "import_retry_exhausted", "导入任务多次重试失败，已中止", false)
		}
		return nil
	})
	if errors.Is(err, jobs.ErrLeaseLost) {
		return false, nil
	}
	if errors.Is(err, errImportSettlementProjectUnavailable) {
		// The project is missing or still locked. Record the dead letter
		// and release quota now. Maintenance can finalize the session and
		// its event once the project is available.
		_, err = store.Fail(ctx, lease, "record_import_batch_error")
		if errors.Is(err, jobs.ErrLeaseLost) {
			return false, nil
		}
	}
	if reportOriginalError {
		return true, errors.Join(batchErr, err)
	}
	return true, err
}

func (s *Service) finishRecordImportFailedTx(ctx context.Context, tx *sql.Tx, tenantID string, row recordImportSessionRow,
	scopeActive bool, errCode, errMsg string, keepHistory bool,
) error {
	projectID, importID := row.session.ProjectID, row.session.ID
	result, err := tx.ExecContext(ctx, `UPDATE record_import_rows
		SET execution_status='skipped',error_code=$4,error_column=NULL,error_message=$5,processed_at=clock_timestamp()
		WHERE (tenant_id,project_id,import_id)=($1,$2,$3::uuid) AND execution_status='pending'`,
		tenantID, projectID, importID, errCode, errMsg)
	if err != nil {
		return err
	}
	skipped, err := result.RowsAffected()
	if err != nil {
		return err
	}
	completed := row.session
	completed.Status = RecordImportStatusFailed
	if completed.CreatedRows > 0 || completed.UpdatedRows > 0 || completed.UnchangedRows > 0 {
		completed.Status = RecordImportStatusPartiallySucceeded
	}
	completed.SkippedRows += int(skipped)
	if _, err := tx.ExecContext(ctx, `UPDATE record_import_sessions
		SET status=$4,skipped_rows=$5,error_code=$6,finished_at=clock_timestamp(),updated_at=GREATEST(updated_at,clock_timestamp()),
			expires_at=CASE WHEN $7::boolean THEN GREATEST(expires_at, clock_timestamp()+make_interval(secs=>$8::integer)) ELSE expires_at END
		WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid)`, tenantID, projectID, importID, completed.Status,
		completed.SkippedRows, errCode, keepHistory, int(recordImportSessionTTL/time.Second)); err != nil {
		return err
	}
	if !scopeActive {
		return nil
	}
	actor, err := row.importActor(tenantID)
	if err != nil {
		return err
	}
	return s.appendRecordImportCompletedEvent(ctx, tx, actor, projectID, completed)
}

// Keep this below the settlement budget to leave time for store.Fail after
// rollback. The wait is independent of jobrunner's other timeouts.
const recordImportProjectLockTimeout = "2s"

var errImportSettlementProjectUnavailable = errors.New("import settlement project unavailable")

func (s *Service) lockRecordImportSettlementProject(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (bool, error) {
	if _, err := tx.ExecContext(ctx, `SET LOCAL lock_timeout = '`+recordImportProjectLockTimeout+`'`); err != nil {
		return false, err
	}
	active, err := s.collaborators.Execution.LockBatchErrorProjectScope(ctx, tx, tenantID, projectID)
	if err != nil {
		if code, _ := platformdb.SQLState(err); code == "55P03" || errors.Is(err, sql.ErrNoRows) {
			return false, errImportSettlementProjectUnavailable
		}
		return false, err
	}
	_, err = tx.ExecContext(ctx, `SET LOCAL lock_timeout TO DEFAULT`)
	return active, err
}

func lockRecordImportMaintenanceProject(ctx context.Context, tx *sql.Tx, tenantID, projectID string) (bool, error) {
	var active bool
	err := tx.QueryRowContext(ctx, `SELECT project_scope_is_active(tenant_id,id) FROM projects
		WHERE (tenant_id,id)=($1,$2) FOR UPDATE SKIP LOCKED`, tenantID, projectID).Scan(&active)
	return active, err
}

const recordImportMaintenanceCandidateSQL = `s.status IN ('pending','running') AND (
	(s.status='running' AND NOT (` + recordImportActiveScopeSQL + `)) OR ` + recordImportBlockedLeaseSQL + `)`

// CleanupExpiredRecordImports settles abandoned running sessions and removes
// a bounded batch of expired session history.
func (s *Service) CleanupExpiredRecordImports(ctx context.Context) (int64, error) {
	ctx = s.collaborators.Execution.BindNotificationWriter(ctx)
	rows, err := s.tx.DB().QueryContext(ctx, `SELECT s.tenant_id,s.project_id,s.id::text FROM record_import_sessions s
		WHERE `+recordImportMaintenanceCandidateSQL+`
		ORDER BY s.expires_at,s.id LIMIT 50`)
	if err != nil {
		return 0, err
	}
	abandoned, err := platformdb.ScanRows(rows, scanRecordImportKey)
	if err != nil {
		return 0, err
	}
	var count int64
	for _, item := range abandoned {
		changed, err := inTransaction(ctx, s.tx, nil, func(tx *sql.Tx) (bool, error) {
			scopeActive, err := lockRecordImportMaintenanceProject(ctx, tx, item.TenantID, item.ScopeID)
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			row, err := scanRecordImportSessionRow(tx.QueryRowContext(ctx, `SELECT `+recordImportSessionColumns+`
				FROM record_import_sessions s WHERE (s.tenant_id,s.project_id,s.id)=($1,$2,$3::uuid)
				AND `+recordImportMaintenanceCandidateSQL+` FOR UPDATE SKIP LOCKED`, item.TenantID, item.ScopeID, item.ID))
			if errors.Is(err, sql.ErrNoRows) {
				return false, nil
			}
			if err != nil {
				return false, err
			}
			var attempts int
			err = tx.QueryRowContext(ctx, `SELECT attempts FROM background_job_leases WHERE
				(queue_kind,tenant_id,scope_id,job_key)=('record_import',$1,$2,$3) AND blocked_at IS NOT NULL`,
				item.TenantID, item.ScopeID, item.ID).Scan(&attempts)
			if errors.Is(err, sql.ErrNoRows) {
				if err := s.finishRecordImportFailedTx(ctx, tx, item.TenantID, row, scopeActive, "import_scope_unavailable", "导入已过期或所属项目已回收", true); err != nil {
					return false, err
				}
				return true, jobs.SettleTx(ctx, tx, item)
			}
			if err != nil {
				return false, err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE record_import_sessions SET attempts=$4
				WHERE (tenant_id,project_id,id)=($1,$2,$3::uuid)`, item.TenantID, item.ScopeID, item.ID, attempts); err != nil {
				return false, err
			}
			return true, s.finishRecordImportFailedTx(ctx, tx, item.TenantID, row, scopeActive, "import_retry_exhausted", "导入任务多次重试失败，已中止", true)
		})
		if err != nil {
			return count, err
		}
		if changed {
			count++
		}
	}
	deleted, err := inTransaction(ctx, s.tx, nil, func(tx *sql.Tx) (int64, error) {
		rows, err := tx.QueryContext(ctx, `WITH expired AS MATERIALIZED (
			SELECT s.tenant_id,s.project_id,s.id FROM record_import_sessions s
			WHERE s.expires_at<=statement_timestamp() AND s.status<>'running'
			AND (s.status<>'pending' OR NOT `+recordImportBlockedLeaseSQL+`)
			ORDER BY s.expires_at,s.id LIMIT 100 FOR UPDATE SKIP LOCKED
		) DELETE FROM record_import_sessions s USING expired
		WHERE (s.tenant_id,s.project_id,s.id)=(expired.tenant_id,expired.project_id,expired.id)
		RETURNING s.tenant_id,s.project_id,s.id::text`)
		if err != nil {
			return 0, err
		}
		expired, err := platformdb.ScanRows(rows, scanRecordImportKey)
		if err != nil {
			return 0, err
		}
		for _, key := range expired {
			if err := jobs.SettleTx(ctx, tx, key); err != nil {
				return 0, err
			}
		}
		return int64(len(expired)), nil
	})
	return count + deleted, err
}
