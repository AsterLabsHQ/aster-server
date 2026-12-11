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

	"ones.local/backend/internal/authz"
	"ones.local/backend/internal/importexportkit"
	platformdb "ones.local/backend/internal/platform/db"
	"ones.local/backend/internal/platform/errs"
)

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

var errImportNeedsExclusiveProject = errors.New("import row can write existing work items")

func (row recordImportSessionRow) importActor(tenantID string) (Actor, error) {
	requestID := row.actorRequestID
	if requestID == "" {
		requestID = "record-import-" + row.session.ID
	}
	var subject authz.Subject
	var err error
	if row.actorInstallationID != "" {
		subject, err = authz.NewInstallationSubject(tenantID, row.actorApplicationID, row.actorInstallationID)
		if err != nil {
			return Actor{}, errs.Unauthorized("invalid_token", "应用访问令牌无效或已过期")
		}
	} else {
		subject, err = authz.NewMemberSubject(tenantID, row.actorMemberID)
		if err != nil {
			return Actor{}, missing("project_not_found", "项目不存在或无法访问")
		}
	}
	return Actor{Subject: subject, RequestID: requestID}, nil
}

func (row recordImportSessionRow) queuedAuthorization() importexportkit.QueuedAuthorization {
	return importexportkit.QueuedAuthorization{
		ImportID: row.session.ID, ProjectID: row.session.ProjectID, Status: row.session.Status,
		MemberID: row.actorMemberID, ApplicationID: row.actorApplicationID, InstallationID: row.actorInstallationID,
		Queued: row.session.QueuedAt != nil, Scopes: row.actorScopes, GrantID: row.actorAuthorizationID,
	}
}

func loadReadyImportRows(ctx context.Context, tx *sql.Tx, tenantID, projectID, importID string, limit int, forUpdate bool) ([]queuedImportRow, error) {
	const query = `SELECT r.row_number, r.row_index, r.raw_cells, r.preview_valid, r.preview_errors,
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

func (s *Service) RunNextRecordImportWithLimits(ctx context.Context, batchSize int, timeBudget time.Duration) (bool, error) {
	ctx = s.collaborators.Execution.BindNotificationWriter(ctx)
	if batchSize <= 0 {
		batchSize = recordImportExecuteBatchSize
	}
	// Step 1: Select one eligible queued import session (running first to finish
	// in-progress work, or pending if within project/tenant concurrency limits).
	var tenantID, projectID, importID string
	err := s.tx.DB().QueryRowContext(ctx, `SELECT s.tenant_id, s.project_id, s.id::text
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
		if plan == nil {
			continue
		}
		for _, peer := range plan.ProjectIDs() {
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

func (s *Service) preflightRecordImportBatch(ctx context.Context, tenantID, projectID, importID string, batchSize int) (
	recordImportSessionRow, map[string]bool, map[int]importexportkit.DateRulePlan, error,
) {
	var (
		row           recordImportSessionRow
		peerTargets   map[string]bool
		dateRulePlans map[int]importexportkit.DateRulePlan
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
		schema, err := s.loadRecordImportSchemaContext(ctx, actor, access, revision, row.session.TypeID)
		if err != nil {
			return err
		}
		source, err := resolveRecordImportSource(row.session.SourceFormat)
		if err != nil {
			return err
		}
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
		dateRulePlans = make(map[int]importexportkit.DateRulePlan, len(readyRows))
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

func (s *Service) executeRecordImportBatch(ctx context.Context, tenantID string, sessionRow recordImportSessionRow,
	peerTargets map[string]bool, dateRuleProjects []string, dateRulePlans map[int]importexportkit.DateRulePlan,
	batchSize int, timeBudget time.Duration,
) (bool, error) {
	projectID := sessionRow.session.ProjectID
	importID := sessionRow.session.ID
	var worked bool
	sharedProjectLock := len(peerTargets) == 0 && dateRulePlans == nil

	run := func(
		ctx context.Context, tx *sql.Tx, actor Actor, lockedRow recordImportSessionRow, configRevision int64,
		lockedProjects map[string]bool, lockAcquiredAt time.Time,
	) error {
		execution := s.collaborators.Execution
		if err := execution.RequireApplicationExecutionSession(ctx, importID); err != nil {
			return err
		}
		if dateRulePlans == nil {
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
		access, err := execution.LoadWriteAccess(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if err := access.CheckCreatable(ctx, lockedRow.session.TypeID); err != nil {
			return err
		}
		schema, err := s.loadRecordImportSchemaContext(ctx, actor, access.ProjectAccess, configRevision, lockedRow.session.TypeID)
		if err != nil {
			return err
		}
		source, err := resolveRecordImportSource(lockedRow.session.SourceFormat)
		if err != nil {
			return err
		}
		columns := source.EvaluateMappings(schema, lockedRow.session.Columns)
		if !recordImportMappingsWritable(columns) {
			return conflict("record_import_mapping_unavailable", "导入列映射已不可用，请重新预览后再提交")
		}
		if sharedProjectLock {
			for _, col := range columns {
				if col.Ignored || col.Status != "matched" {
					continue
				}
				category := schema.byID[col.Target].Category
				if col.Target == importColParent || category == "relation" || category == "cross_space_field" {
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

		outcomes := make([]importRowOutcome, 0, len(batch))
		var createdDelta, failedDelta, skippedDelta int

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
				ctx, access, importID, configRevision,
				source, schema, columns, members, selfHierarchyRel,
				item, datePlan, lockedProjects,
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
			if err := s.appendRecordImportCompletedEvent(ctx, tx, actor, projectID, completed); err != nil {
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
	}
	err := s.writeRecordImportBatchProjects(ctx, tenantID, sessionRow, peerTargets, dateRuleProjects, sharedProjectLock, run)
	if errors.Is(err, errImportNeedsExclusiveProject) && sharedProjectLock {
		// Roll back before reacquiring the ordered project locks in write mode.
		worked, sharedProjectLock = false, false
		err = s.writeRecordImportBatchProjects(ctx, tenantID, sessionRow, peerTargets, dateRuleProjects, sharedProjectLock, run)
	}
	return worked, err
}

func (s *Service) writeRecordImportBatchProjects(ctx context.Context, tenantID string, row recordImportSessionRow,
	targets map[string]bool, dateRuleProjects []string, sharedProjectLock bool,
	run func(context.Context, *sql.Tx, Actor, recordImportSessionRow, int64, map[string]bool, time.Time) error,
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
		var proof importexportkit.LockedInstallation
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

func executeSingleImportRow(ctx context.Context, access importexportkit.WriteProjectAccess,
	importID string, configRevision int64,
	source recordImportSource, schema recordImportSchemaContext, columns []RecordImportColumn, members recordImportMemberDirectory,
	selfHierarchyRel *Relation, item queuedImportRow,
	dateRules importexportkit.DateRulePlan, lockedProjects map[string]bool,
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
			return "", importColParent, invalid("invalid_hierarchy_parent_type", "当前工作项类型未配置同类型父子层级关系，无法通过 #行号 引用同文件行")
		}
	} else if parsed.parentRecordID != "" && !schema.kind.IsTask {
		parentRec, err := access.VisibleRecord(ctx, parsed.parentRecordID)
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

	recordID, err := access.CreateRecord(ctx, configRevision, importID, parsed.input, dateRules, lockedProjects)
	if err != nil {
		return "", mapPrepareErrorColumn(err), err
	}
	return recordID, "", nil
}

func firstPreviewRowError(errs []RecordImportRowError) (code, col, msg string) {
	if len(errs) == 0 {
		return "invalid_import_row", "", "预览校验未通过"
	}
	return errs[0].Code, errs[0].Column, errs[0].Message
}

func (s *Service) appendRecordImportCompletedEvent(ctx context.Context, tx *sql.Tx, actor Actor, projectID string, session RecordImportSession) error {
	return s.collaborators.Execution.AppendCompleted(ctx, tx, actor, projectID, importexportkit.Completion{
		ImportID: session.ID, TypeID: session.TypeID, Status: session.Status, TotalRows: session.TotalRows,
		CreatedRows: session.CreatedRows, FailedRows: session.FailedRows, SkippedRows: session.SkippedRows,
	})
}

func (s *Service) handleRecordImportBatchError(ctx context.Context, tenantID, projectID, importID string, batchErr error) (bool, error) {
	reportOriginalError := true
	err := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		scopeActive, err := s.collaborators.Execution.LockBatchErrorProjectScope(ctx, tx, tenantID, projectID)
		if errors.Is(err, sql.ErrNoRows) {
			reportOriginalError = false
			return batchErr
		}
		if err != nil {
			return err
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
				actor, err := row.importActor(tenantID)
				if err != nil {
					return err
				}
				if err := s.appendRecordImportCompletedEvent(ctx, tx, actor, projectID, completed); err != nil {
					return err
				}
			}
			return nil
		}

		var domain *Error
		if errors.As(batchErr, &domain) && domain.Status >= 400 && domain.Status < 500 {
			if err := finishFailed(domain.Code, domain.Message); err != nil {
				return err
			}
			reportOriginalError = false
			return nil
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
				reportOriginalError = false
				return batchErr
			}
			return err
		}
		if exhausted {
			if err := finishFailed("import_retry_exhausted", "导入任务多次重试失败，已中止"); err != nil {
				return err
			}
		}
		return nil
	})
	if reportOriginalError {
		return true, errors.Join(batchErr, err)
	}
	return true, err
}

// CleanupExpiredRecordImports deletes expired sessions and their cascaded rows.
func (s *Service) CleanupExpiredRecordImports(ctx context.Context) (int64, error) {
	return inTransaction(ctx, s.tx, nil, func(tx *sql.Tx) (int64, error) {
		result, err := tx.ExecContext(ctx, `DELETE FROM record_import_sessions WHERE expires_at <= clock_timestamp()`)
		if err != nil {
			return 0, err
		}
		return result.RowsAffected()
	})
}
