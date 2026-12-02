package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"
)

const (
	RecordImportStatusPending            = "pending"
	RecordImportStatusRunning            = "running"
	RecordImportStatusSucceeded          = "succeeded"
	RecordImportStatusPartiallySucceeded = "partially_succeeded"
	RecordImportStatusFailed             = "failed"
	RecordImportStatusCanceled           = "canceled"

	recordImportSessionTTL      = 7 * 24 * time.Hour
	recordImportInsertBatchSize = 100
	recordImportReadBatchSize   = 200
	recordImportCacheCap        = 2000
)

type CreateRecordImportInput struct {
	TypeID       string
	SourceFormat string
	FileFormat   string
	FileName     string
	Content      io.Reader
}

type RecordImportColumnMappingInput struct {
	Index   int    `json:"index"`
	Target  string `json:"target,omitempty"`
	Ignored bool   `json:"ignored,omitempty"`
}

type UpdateRecordImportMappingInput struct {
	ExpectedMappingRevision *int64                           `json:"expectedMappingRevision,omitempty"`
	Columns                 []RecordImportColumnMappingInput `json:"columns"`
}

type RecordImportRowError struct {
	RowNumber int    `json:"rowNumber"`
	Column    string `json:"column,omitempty"`
	Code      string `json:"code"`
	Message   string `json:"message"`
}

type RecordImportSession struct {
	ID                     string               `json:"id"`
	ProjectID              string               `json:"projectId"`
	TypeID                 string               `json:"typeId"`
	SourceFormat           string               `json:"sourceFormat"`
	FileFormat             string               `json:"fileFormat"`
	FileName               string               `json:"fileName"`
	HeaderMode             string               `json:"headerMode"`
	HeaderRows             int                  `json:"headerRows"`
	Columns                []RecordImportColumn `json:"columns"`
	MappingRevision        int64                `json:"mappingRevision"`
	Status                 string               `json:"status"`
	TotalRows              int                  `json:"totalRows"`
	ValidRows              int                  `json:"validRows"`
	ErrorRows              int                  `json:"errorRows"`
	CreatedRows            int                  `json:"createdRows"`
	FailedRows             int                  `json:"failedRows"`
	SkippedRows            int                  `json:"skippedRows"`
	PreviewHash            string               `json:"previewHash,omitempty"`
	PreviewConfigRevision  *int64               `json:"previewConfigRevision,omitempty"`
	PreviewMappingRevision *int64               `json:"previewMappingRevision,omitempty"`
	PreviewedAt            *time.Time           `json:"previewedAt,omitempty"`
	QueuedAt               *time.Time           `json:"queuedAt,omitempty"`
	StartedAt              *time.Time           `json:"startedAt,omitempty"`
	FinishedAt             *time.Time           `json:"finishedAt,omitempty"`
	CanceledAt             *time.Time           `json:"canceledAt,omitempty"`
	ErrorCode              string               `json:"errorCode,omitempty"`
	CreatedAt              time.Time            `json:"createdAt"`
	UpdatedAt              time.Time            `json:"updatedAt"`
	ExpiresAt              time.Time            `json:"expiresAt"`
}

type RecordImportPreviewResult struct {
	ImportID        string                 `json:"importId"`
	ConfigRevision  int64                  `json:"configRevision"`
	MappingRevision int64                  `json:"mappingRevision"`
	TotalRows       int                    `json:"totalRows"`
	CreatableRows   int                    `json:"creatableRows"`
	ErrorRows       int                    `json:"errorRows"`
	Columns         []RecordImportColumn   `json:"columns"`
	ColumnErrors    []RecordImportColumn   `json:"columnErrors"`
	RowErrors       []RecordImportRowError `json:"rowErrors"`
	PreviewHash     string                 `json:"previewHash,omitempty"`
}

type recordImportSessionRow struct {
	session             RecordImportSession
	actorMemberID       string
	actorApplicationID  string
	actorInstallationID string
	actorScopes         []string
	actorRequestID      string
	applyConfigRevision *int64
	applyIdempotencyKey string
	applyRequestHash    []byte
	attempts            int
}

type stagedImportRow struct {
	RowNumber int      `json:"row_number"`
	RowIndex  int      `json:"row_index"`
	RawCells  []string `json:"raw_cells"`
}

type previewRowUpdatePayload struct {
	RowNumber       int                    `json:"row_number"`
	PreviewValid    bool                   `json:"preview_valid"`
	PreviewErrors   []RecordImportRowError `json:"preview_errors"`
	ParentRowNumber int                    `json:"parent_row_number"`
}

func recordImportNotFound() error {
	return missing("record_import_not_found", "导入会话不存在或无法访问")
}

func recordImportNotEditable() error {
	return conflict("record_import_not_editable", "当前导入任务已提交或结束，无法修改映射或重新预览")
}

func normalizeRecordImportSourceFormat(raw string) (string, error) {
	source := strings.ToLower(strings.TrimSpace(raw))
	if source == "" {
		return RecordImportSourceOnes, nil
	}
	if source != RecordImportSourceOnes {
		return "", invalid("unsupported_import_source", "暂不支持该导入来源格式，当前仅支持 ones")
	}
	return source, nil
}

func resolveRecordImportFileFormat(explicitFormat, fileName string) (string, error) {
	if strings.TrimSpace(explicitFormat) != "" {
		return normalizeRecordImportFormat(explicitFormat, "")
	}
	switch strings.ToLower(path.Ext(strings.TrimSpace(fileName))) {
	case ".xlsx":
		return RecordImportFormatXLSX, nil
	case ".csv":
		return RecordImportFormatCSV, nil
	default:
		return "", invalid("invalid_import_format", "无法识别导入文件格式，请上传 .xlsx 或 .csv 文件")
	}
}

func normalizeRecordImportFileName(raw, format string) (string, error) {
	name := strings.TrimSpace(raw)
	if idx := strings.LastIndexAny(name, `/\`); idx >= 0 {
		name = strings.TrimSpace(name[idx+1:])
	}
	if strings.ContainsFunc(name, unicode.IsControl) {
		return "", invalid("invalid_import_file_name", "导入文件名包含无效字符")
	}
	if name == "" || name == "." || name == ".." {
		return "import." + format, nil
	}
	if utf8.RuneCountInString(name) > 255 {
		return "", invalid("invalid_import_file_name", "导入文件名不能超过 255 个字符")
	}
	return name, nil
}

func sessionActorMatches(actor Principal, memberID, installationID string) bool {
	if actor.IsApplication() {
		return installationID != "" && installationID == actor.InstallationID
	}
	return memberID != "" && memberID == actor.MemberID
}

const recordImportSessionColumns = `id::text, project_id, type_id, source_format, file_format, file_name,
	header_mode, header_rows, columns, mapping_revision, status,
	total_rows, valid_rows, error_rows, created_rows, failed_rows, skipped_rows,
	COALESCE(preview_hash, ''), preview_config_revision, preview_mapping_revision, previewed_at,
	queued_at, started_at, finished_at, canceled_at, COALESCE(error_code, ''),
	created_at, updated_at, expires_at,
	COALESCE(actor_member_id, ''), COALESCE(actor_application_id, ''), COALESCE(actor_installation_id, ''),
	to_jsonb(actor_scopes), actor_request_id, apply_config_revision, COALESCE(apply_idempotency_key, ''), apply_request_hash, attempts`

func scanRecordImportSessionRow(row scanner) (recordImportSessionRow, error) {
	var out recordImportSessionRow
	var columnsRaw, actorScopesRaw []byte
	var previewConfigRev, previewMappingRev, applyConfigRev sql.NullInt64
	var previewedAt, queuedAt, startedAt, finishedAt, canceledAt sql.NullTime
	err := row.Scan(
		&out.session.ID,
		&out.session.ProjectID,
		&out.session.TypeID,
		&out.session.SourceFormat,
		&out.session.FileFormat,
		&out.session.FileName,
		&out.session.HeaderMode,
		&out.session.HeaderRows,
		&columnsRaw,
		&out.session.MappingRevision,
		&out.session.Status,
		&out.session.TotalRows,
		&out.session.ValidRows,
		&out.session.ErrorRows,
		&out.session.CreatedRows,
		&out.session.FailedRows,
		&out.session.SkippedRows,
		&out.session.PreviewHash,
		&previewConfigRev,
		&previewMappingRev,
		&previewedAt,
		&queuedAt,
		&startedAt,
		&finishedAt,
		&canceledAt,
		&out.session.ErrorCode,
		&out.session.CreatedAt,
		&out.session.UpdatedAt,
		&out.session.ExpiresAt,
		&out.actorMemberID,
		&out.actorApplicationID,
		&out.actorInstallationID,
		&actorScopesRaw,
		&out.actorRequestID,
		&applyConfigRev,
		&out.applyIdempotencyKey,
		&out.applyRequestHash,
		&out.attempts,
	)
	if err != nil {
		return recordImportSessionRow{}, err
	}
	if err := json.Unmarshal(columnsRaw, &out.session.Columns); err != nil {
		return recordImportSessionRow{}, err
	}
	if out.session.Columns == nil {
		out.session.Columns = []RecordImportColumn{}
	}
	if len(actorScopesRaw) > 0 {
		if err := json.Unmarshal(actorScopesRaw, &out.actorScopes); err != nil {
			return recordImportSessionRow{}, err
		}
	}
	if previewConfigRev.Valid {
		v := previewConfigRev.Int64
		out.session.PreviewConfigRevision = &v
	}
	if previewMappingRev.Valid {
		v := previewMappingRev.Int64
		out.session.PreviewMappingRevision = &v
	}
	if applyConfigRev.Valid {
		v := applyConfigRev.Int64
		out.applyConfigRevision = &v
	}
	if previewedAt.Valid {
		t := previewedAt.Time
		out.session.PreviewedAt = &t
	}
	if queuedAt.Valid {
		t := queuedAt.Time
		out.session.QueuedAt = &t
	}
	if startedAt.Valid {
		t := startedAt.Time
		out.session.StartedAt = &t
	}
	if finishedAt.Valid {
		t := finishedAt.Time
		out.session.FinishedAt = &t
	}
	if canceledAt.Valid {
		t := canceledAt.Time
		out.session.CanceledAt = &t
	}
	return out, nil
}

func loadRecordImportSessionRow(ctx context.Context, tx *sql.Tx, tenantID, projectID, importID string, forUpdate bool) (recordImportSessionRow, error) {
	if !ValidRecordImportID(importID) {
		return recordImportSessionRow{}, recordImportNotFound()
	}
	query := `SELECT ` + recordImportSessionColumns + `
		FROM record_import_sessions
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid AND expires_at > clock_timestamp()`
	if forUpdate {
		query += ` FOR UPDATE`
	}
	row, err := scanRecordImportSessionRow(tx.QueryRowContext(ctx, query, tenantID, projectID, importID))
	if errors.Is(err, sql.ErrNoRows) {
		return recordImportSessionRow{}, recordImportNotFound()
	}
	return row, err
}

func insertRecordImportRowBatch(ctx context.Context, tx *sql.Tx, tenantID, projectID, importID string, rows []stagedImportRow) error {
	if len(rows) == 0 {
		return nil
	}
	payload, err := json.Marshal(rows)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO record_import_rows
		(tenant_id, project_id, import_id, row_number, row_index, raw_cells)
		SELECT $1, $2, $3::uuid, v.row_number, v.row_index, v.raw_cells
		FROM jsonb_to_recordset($4::jsonb) AS v(
			row_number integer,
			row_index integer,
			raw_cells jsonb
		)`, tenantID, projectID, importID, string(payload))
	return err
}

func updateRecordImportRowPreviewBatch(ctx context.Context, tx *sql.Tx, tenantID, projectID, importID string, updates []previewRowUpdatePayload) error {
	if len(updates) == 0 {
		return nil
	}
	payload, err := json.Marshal(updates)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `UPDATE record_import_rows r
		SET preview_valid = v.preview_valid,
			preview_errors = v.preview_errors,
			parent_row_number = NULLIF(v.parent_row_number, 0)
		FROM jsonb_to_recordset($4::jsonb) AS v(
			row_number integer,
			preview_valid boolean,
			preview_errors jsonb,
			parent_row_number integer
		)
		WHERE r.tenant_id = $1 AND r.project_id = $2 AND r.import_id = $3::uuid AND r.row_number = v.row_number`,
		tenantID, projectID, importID, string(payload))
	return err
}

func (s *Store) CreateRecordImport(ctx context.Context, actor Principal, projectID string, input CreateRecordImportInput) (RecordImportSession, error) {
	if actor.automation != nil {
		return RecordImportSession{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(projectID) {
		return RecordImportSession{}, missing("project_not_found", "项目不存在或无法访问")
	}
	if !configIdentifier.MatchString(input.TypeID) {
		return RecordImportSession{}, invalid("unknown_type", "请选择当前项目的工作项类型")
	}
	sourceFormat, err := normalizeRecordImportSourceFormat(input.SourceFormat)
	if err != nil {
		return RecordImportSession{}, err
	}
	fileFormat, err := resolveRecordImportFileFormat(input.FileFormat, input.FileName)
	if err != nil {
		return RecordImportSession{}, err
	}
	fileName, err := normalizeRecordImportFileName(input.FileName, fileFormat)
	if err != nil {
		return RecordImportSession{}, err
	}
	if input.Content == nil {
		return RecordImportSession{}, invalid("empty_import_file", "请上传要导入的文件")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RecordImportSession{}, err
	}
	defer tx.Rollback()

	revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
	if err != nil {
		return RecordImportSession{}, err
	}
	if revision == 0 {
		return RecordImportSession{}, conflict("project_unpublished", "项目尚未发布工作项配置")
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordImportSession{}, err
	}
	if _, _, err := access.loadCreatableRecordType(ctx, input.TypeID, false); err != nil {
		return RecordImportSession{}, err
	}
	schema, err := loadRecordImportSchemaContext(ctx, access, revision, input.TypeID)
	if err != nil {
		return RecordImportSession{}, err
	}

	importID, err := newSystemID()
	if err != nil {
		return RecordImportSession{}, err
	}
	now := time.Now().UTC().Truncate(time.Microsecond)
	expiresAt := now.Add(recordImportSessionTTL)

	var actorMemberID, actorAppID, actorInstallID string
	if actor.IsApplication() {
		actorAppID = actor.AppID
		actorInstallID = actor.InstallationID
	} else {
		actorMemberID = actor.MemberID
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO record_import_sessions (
			tenant_id, project_id, id, type_id, source_format, file_format, file_name,
			header_mode, header_rows, columns, mapping_revision, status, total_rows,
			actor_member_id, actor_application_id, actor_installation_id, actor_request_id,
			created_at, updated_at, expires_at
		) VALUES (
			$1, $2, $3::uuid, $4, $5, $6, $7,
			'id', 1, '[]'::jsonb, 1, $8, 0,
			NULLIF($9, ''), NULLIF($10, ''), NULLIF($11, ''), $12,
			$13, $13, $14
		)`,
		actor.TenantID, projectID, importID, input.TypeID, sourceFormat, fileFormat, fileName,
		RecordImportStatusPending, actorMemberID, actorAppID, actorInstallID, actor.RequestID,
		now, expiresAt); err != nil {
		return RecordImportSession{}, err
	}

	batch := make([]stagedImportRow, 0, recordImportInsertBatchSize)
	rowIndex := 0
	headerMode, headerRows, columns, totalRows, err := parseRecordImportStream(schema, fileFormat, input.Content, func(rowNumber int, cells []string) error {
		rowIndex++
		rowCells := cells
		if rowCells == nil {
			rowCells = []string{}
		}
		batch = append(batch, stagedImportRow{
			RowNumber: rowNumber,
			RowIndex:  rowIndex,
			RawCells:  rowCells,
		})
		if len(batch) >= recordImportInsertBatchSize {
			if err := insertRecordImportRowBatch(ctx, tx, actor.TenantID, projectID, importID, batch); err != nil {
				return err
			}
			batch = batch[:0]
		}
		return nil
	})
	if err != nil {
		return RecordImportSession{}, err
	}
	if err := insertRecordImportRowBatch(ctx, tx, actor.TenantID, projectID, importID, batch); err != nil {
		return RecordImportSession{}, err
	}
	if columns == nil {
		columns = []RecordImportColumn{}
	}
	columnsJSON, err := json.Marshal(columns)
	if err != nil {
		return RecordImportSession{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE record_import_sessions
		SET header_mode = $4, header_rows = $5, columns = $6::jsonb, total_rows = $7
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid`,
		actor.TenantID, projectID, importID, headerMode, headerRows, string(columnsJSON), totalRows); err != nil {
		return RecordImportSession{}, err
	}
	if err := tx.Commit(); err != nil {
		return RecordImportSession{}, err
	}
	return RecordImportSession{
		ID:              importID,
		ProjectID:       projectID,
		TypeID:          input.TypeID,
		SourceFormat:    sourceFormat,
		FileFormat:      fileFormat,
		FileName:        fileName,
		HeaderMode:      headerMode,
		HeaderRows:      headerRows,
		Columns:         columns,
		MappingRevision: 1,
		Status:          RecordImportStatusPending,
		TotalRows:       totalRows,
		CreatedAt:       now,
		UpdatedAt:       now,
		ExpiresAt:       expiresAt,
	}, nil
}

func (s *Store) RecordImport(ctx context.Context, actor Principal, projectID, importID string) (RecordImportSession, error) {
	if actor.automation != nil {
		return RecordImportSession{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(projectID) {
		return RecordImportSession{}, missing("project_not_found", "项目不存在或无法访问")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordImportSession{}, err
	}
	defer tx.Rollback()

	if _, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true); err != nil {
		return RecordImportSession{}, err
	}
	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordImportSession{}, err
	}
	row, err := loadRecordImportSessionRow(ctx, tx, actor.TenantID, projectID, importID, false)
	if err != nil {
		return RecordImportSession{}, err
	}
	if !access.admin && !sessionActorMatches(actor, row.actorMemberID, row.actorInstallationID) {
		return RecordImportSession{}, recordImportNotFound()
	}
	return row.session, tx.Commit()
}

func (s *Store) UpdateRecordImportMapping(ctx context.Context, actor Principal, projectID, importID string, input UpdateRecordImportMappingInput) (RecordImportSession, error) {
	if actor.automation != nil {
		return RecordImportSession{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(projectID) {
		return RecordImportSession{}, missing("project_not_found", "项目不存在或无法访问")
	}
	if input.ExpectedMappingRevision != nil && *input.ExpectedMappingRevision < 1 {
		return RecordImportSession{}, invalid("invalid_revision", "预期映射修订号须为正整数")
	}
	if len(input.Columns) == 0 {
		return RecordImportSession{}, invalid("invalid_import_mapping", "请至少指定一列映射更新")
	}
	if len(input.Columns) > MaxRecordImportColumns {
		return RecordImportSession{}, importColumnLimitError()
	}
	seenIdx := make(map[int]bool, len(input.Columns))
	for _, item := range input.Columns {
		if item.Index < 0 || seenIdx[item.Index] {
			return RecordImportSession{}, invalid("invalid_import_mapping", "列索引无效或存在重复")
		}
		seenIdx[item.Index] = true
		trimmedTarget := strings.TrimSpace(item.Target)
		if item.Ignored {
			if trimmedTarget != "" {
				return RecordImportSession{}, invalid("invalid_import_mapping", "忽略列不能同时指定目标字段")
			}
			continue
		}
		if trimmedTarget == "" || len(trimmedTarget) > 256 || strings.ContainsFunc(trimmedTarget, unicode.IsControl) {
			return RecordImportSession{}, invalid("invalid_import_mapping", "非忽略列须指定有效的目标字段 ID")
		}
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RecordImportSession{}, err
	}
	defer tx.Rollback()

	revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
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
	if row.session.Status != RecordImportStatusPending || row.session.QueuedAt != nil {
		return RecordImportSession{}, recordImportNotEditable()
	}
	if input.ExpectedMappingRevision != nil && *input.ExpectedMappingRevision != row.session.MappingRevision {
		return RecordImportSession{}, conflict("stale_import_mapping_revision", "列映射已被更新，请刷新后重试")
	}
	for _, item := range input.Columns {
		if item.Index >= len(row.session.Columns) {
			return RecordImportSession{}, invalid("invalid_import_mapping", "列索引超出导入文件范围")
		}
	}

	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordImportSession{}, err
	}
	if _, _, err := access.loadCreatableRecordType(ctx, row.session.TypeID, false); err != nil {
		return RecordImportSession{}, err
	}
	schema, err := loadRecordImportSchemaContext(ctx, access, revision, row.session.TypeID)
	if err != nil {
		return RecordImportSession{}, err
	}

	updatedCols := slices.Clone(row.session.Columns)
	for _, item := range input.Columns {
		col := &updatedCols[item.Index]
		if item.Ignored {
			col.Ignored = true
			col.Target = ""
		} else {
			col.Ignored = false
			col.Target = strings.TrimSpace(item.Target)
		}
	}
	evaluated := evaluateRecordImportColumnMappings(schema, updatedCols)
	columnsJSON, err := json.Marshal(evaluated)
	if err != nil {
		return RecordImportSession{}, err
	}
	nextMappingRevision := row.session.MappingRevision + 1

	var updatedAt time.Time
	if err := tx.QueryRowContext(ctx, `UPDATE record_import_sessions
		SET columns = $4::jsonb,
			mapping_revision = $5,
			valid_rows = 0,
			error_rows = 0,
			preview_hash = NULL,
			preview_config_revision = NULL,
			preview_mapping_revision = NULL,
			previewed_at = NULL,
			updated_at = GREATEST(updated_at, clock_timestamp())
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid
		RETURNING updated_at`,
		actor.TenantID, projectID, importID, string(columnsJSON), nextMappingRevision).Scan(&updatedAt); err != nil {
		return RecordImportSession{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE record_import_rows
		SET preview_valid = NULL, preview_errors = NULL, parent_row_number = NULL
		WHERE tenant_id = $1 AND project_id = $2 AND import_id = $3::uuid`,
		actor.TenantID, projectID, importID); err != nil {
		return RecordImportSession{}, err
	}
	if err := tx.Commit(); err != nil {
		return RecordImportSession{}, err
	}

	session := row.session
	session.Columns = evaluated
	session.MappingRevision = nextMappingRevision
	session.ValidRows = 0
	session.ErrorRows = 0
	session.PreviewHash = ""
	session.PreviewConfigRevision = nil
	session.PreviewMappingRevision = nil
	session.PreviewedAt = nil
	session.UpdatedAt = updatedAt
	return session, nil
}

type importCachedRecord struct {
	visible bool
	record  Record
}

type importPeerProjectAccess struct {
	allowed bool
	access  recordAccess
}

type recordImportPreviewChecker struct {
	tx                      *sql.Tx
	access                  recordAccess
	actor                   Principal
	projectID               string
	localRecords            map[string]importCachedRecord
	parentDepths            map[string]int
	relationCounts          map[string]int
	peerProjects            map[string]importPeerProjectAccess
	crossSpaceRelations     map[string]CrossSpaceRelation
	crossSpacePeerRecords   map[string]bool
	crossSpacePeerEndpoints map[string]crossSpaceLinkRecord
}

func newRecordImportPreviewChecker(tx *sql.Tx, access recordAccess) *recordImportPreviewChecker {
	return &recordImportPreviewChecker{
		tx:                      tx,
		access:                  access,
		actor:                   access.actor,
		projectID:               access.projectID,
		localRecords:            make(map[string]importCachedRecord),
		parentDepths:            make(map[string]int),
		relationCounts:          make(map[string]int),
		peerProjects:            make(map[string]importPeerProjectAccess),
		crossSpaceRelations:     make(map[string]CrossSpaceRelation),
		crossSpacePeerRecords:   make(map[string]bool),
		crossSpacePeerEndpoints: make(map[string]crossSpaceLinkRecord),
	}
}

func (c *recordImportPreviewChecker) loadVisibleLocalRecord(ctx context.Context, recordID string) (Record, bool, error) {
	if cached, ok := c.localRecords[recordID]; ok {
		return cached.record, cached.visible, nil
	}
	if len(c.localRecords) >= recordImportCacheCap {
		clear(c.localRecords)
	}
	if err := c.access.requireRecordVisibility(ctx, recordID, true); err != nil {
		var domain *Error
		if errors.As(err, &domain) && domain.Status == 404 {
			c.localRecords[recordID] = importCachedRecord{visible: false}
			return Record{}, false, nil
		}
		return Record{}, false, err
	}
	rec, err := findRecord(ctx, c.tx, c.actor.TenantID, c.projectID, recordID)
	if err != nil {
		var domain *Error
		if errors.As(err, &domain) && domain.Status == 404 {
			c.localRecords[recordID] = importCachedRecord{visible: false}
			return Record{}, false, nil
		}
		return Record{}, false, err
	}
	c.localRecords[recordID] = importCachedRecord{visible: true, record: rec}
	return rec, true, nil
}

func (c *recordImportPreviewChecker) hierarchyAncestorDepth(ctx context.Context, recordID string, isTask bool) (int, error) {
	cacheKey := recordID
	if isTask {
		cacheKey = "task:" + recordID
	}
	if d, ok := c.parentDepths[cacheKey]; ok {
		return d, nil
	}
	var query string
	if isTask {
		query = `WITH RECURSIVE ancestors(id, depth) AS (
			SELECT $3::uuid, 0
			UNION ALL
			SELECT t.owner_id, ancestors.depth + 1
			FROM ancestors
			JOIN tasks t ON (t.tenant_id, t.project_id, t.id) = ($1, $2, ancestors.id)
			WHERE t.owner_id IS NOT NULL AND ancestors.depth < $4
		)
		SELECT COALESCE(max(depth), 0) FROM ancestors`
	} else {
		query = `WITH RECURSIVE ancestors(id, depth) AS (
			SELECT $3::uuid, 0
			UNION ALL
			SELECT link.source_id, ancestors.depth + 1
			FROM ancestors
			JOIN record_links link ON (link.tenant_id, link.project_id, link.target_id) = ($1, $2, ancestors.id)
			WHERE link.hierarchy AND ancestors.depth < $4
		)
		SELECT COALESCE(max(depth), 0) FROM ancestors`
	}
	var depth int
	if err := c.tx.QueryRowContext(ctx, query, c.actor.TenantID, c.projectID, recordID, maxRecordHierarchyDepth+1).Scan(&depth); err != nil {
		return 0, err
	}
	c.parentDepths[cacheKey] = depth
	return depth, nil
}

func (c *recordImportPreviewChecker) existingRelationCount(ctx context.Context, relationID, side, recordID string) (int, error) {
	key := relationID + ":" + side + ":" + recordID
	if count, ok := c.relationCounts[key]; ok {
		return count, nil
	}
	var query string
	if side == "source" {
		query = `SELECT COUNT(*) FROM record_links WHERE tenant_id = $1 AND project_id = $2 AND relation_id = $3 AND source_id = $4::uuid`
	} else {
		query = `SELECT COUNT(*) FROM record_links WHERE tenant_id = $1 AND project_id = $2 AND relation_id = $3 AND target_id = $4::uuid`
	}
	var count int
	if err := c.tx.QueryRowContext(ctx, query, c.actor.TenantID, c.projectID, relationID, recordID).Scan(&count); err != nil {
		return 0, err
	}
	c.relationCounts[key] = count
	return count, nil
}

func (c *recordImportPreviewChecker) validateCrossSpaceTarget(ctx context.Context, link parsedImportCrossSpaceLink) error {
	peerAuth, ok := c.peerProjects[link.PeerProjectID]
	if !ok {
		revision, _, err := authorizeRecordForm(ctx, c.tx, c.actor, link.PeerProjectID, true)
		var domain *Error
		if (errors.As(err, &domain) && (domain.Status == 403 || domain.Status == 404)) || (err == nil && revision == 0) {
			c.peerProjects[link.PeerProjectID] = importPeerProjectAccess{allowed: false}
			return invisibleRecord()
		}
		if err != nil {
			return err
		}
		peerAccess, err := loadRecordAccess(ctx, c.tx, c.actor, link.PeerProjectID)
		if err != nil {
			var dom *Error
			if errors.As(err, &dom) && (dom.Status == 403 || dom.Status == 404) {
				c.peerProjects[link.PeerProjectID] = importPeerProjectAccess{allowed: false}
				return invisibleRecord()
			}
			return err
		}
		peerAuth = importPeerProjectAccess{allowed: true, access: peerAccess}
		c.peerProjects[link.PeerProjectID] = peerAuth
	}
	if !peerAuth.allowed {
		return invisibleRecord()
	}

	peerKey := link.PeerProjectID + ":" + link.TargetRecordID
	visible, checked := c.crossSpacePeerRecords[peerKey]
	if !checked {
		if len(c.crossSpacePeerRecords) >= recordImportCacheCap {
			clear(c.crossSpacePeerRecords)
			clear(c.crossSpacePeerEndpoints)
		}
		if err := peerAuth.access.requireRecordVisibility(ctx, link.TargetRecordID, true); err != nil {
			var domain *Error
			if errors.As(err, &domain) && domain.Status == 404 {
				c.crossSpacePeerRecords[peerKey] = false
				return invisibleRecord()
			}
			return err
		}
		if err := requireCrossSpaceLinkRecordUpdate(ctx, peerAuth.access, link.TargetRecordID); err != nil {
			var domain *Error
			if errors.As(err, &domain) && (domain.Status == 403 || domain.Status == 404) {
				c.crossSpacePeerRecords[peerKey] = false
				return invisibleRecord()
			}
			return err
		}
		endpoint, err := loadCrossSpaceLinkRecord(ctx, c.tx, c.actor.TenantID, link.PeerProjectID, link.TargetRecordID)
		if err != nil {
			var domain *Error
			if errors.As(err, &domain) && domain.Status == 404 {
				c.crossSpacePeerRecords[peerKey] = false
				return invisibleRecord()
			}
			return err
		}
		c.crossSpacePeerRecords[peerKey] = true
		c.crossSpacePeerEndpoints[peerKey] = endpoint
		visible = true
	}
	if !visible {
		return invisibleRecord()
	}

	rel, relCached := c.crossSpaceRelations[link.RelationID]
	if !relCached {
		loaded, err := loadCrossSpaceRelation(ctx, c.tx, c.actor.TenantID, link.RelationID, false)
		if err != nil {
			var domain *Error
			if errors.As(err, &domain) && domain.Status == 404 {
				return invisibleRecord()
			}
			return err
		}
		rel = loaded
		c.crossSpaceRelations[link.RelationID] = rel
	}
	if rel.State != crossSpaceRelationActive {
		return invisibleRecord()
	}
	peerEndpoint := c.crossSpacePeerEndpoints[peerKey]
	if peerEndpoint.typeDisabled {
		return invisibleRecord()
	}
	if !peerEndpoint.matches(rel.Source) && !peerEndpoint.matches(rel.Target) {
		return invalid("invalid_cross_space_link_endpoint", "工作项类型、定义来源或流程不符合跨空间关系")
	}
	return nil
}

func applyImportFieldDefaults(values map[string]json.RawMessage, kind ProjectWorkItemType) map[string]json.RawMessage {
	merged := make(map[string]json.RawMessage, len(values)+len(kind.FieldBindings))
	for k, v := range values {
		merged[k] = v
	}
	for _, binding := range kind.FieldBindings {
		if _, provided := values[binding.FieldID]; !provided && binding.DefaultValue != nil {
			merged[binding.FieldID] = binding.DefaultValue
		}
	}
	return merged
}

func checkImportRequiredFields(schema recordImportSchemaContext, merged map[string]json.RawMessage, parsed *parsedImportRow) {
	fields := projectTypeFields(schema.definition, schema.kind)
	reportedHidden := false
	reportedField := make(map[string]bool)
	reportMissing := func(fieldID string) {
		if reportedField[fieldID] || parsed.erroredColumns[fieldID] {
			return
		}
		reportedField[fieldID] = true
		target, ok := schema.byID[fieldID]
		if !ok || target.Hidden {
			if !reportedHidden {
				reportedHidden = true
				parsed.addError("", "required_field", "请填写所有必填字段")
			}
			return
		}
		parsed.addError(fieldID, "required_field", "必填字段「"+target.Name+"」不能为空")
	}
	for _, binding := range schema.kind.FieldBindings {
		if binding.Required && merged[binding.FieldID] == nil {
			reportMissing(binding.FieldID)
		}
	}
	if form := definitionRecordForm(schema.definition, schema.kind.CreateFormID); form != nil {
		for _, item := range form.Fields {
			if (item.Required || projectFormConditionMatches(item.RequiredWhen, merged)) &&
				!recordFormHasRequiredValue(fields[item.FieldID], merged[item.FieldID]) {
				reportMissing(item.FieldID)
			}
		}
	}
}

func checkRelationTargetFilterMatch(values map[string]json.RawMessage, rel Relation) bool {
	if rel.TargetFieldID == "" {
		return true
	}
	raw := values[rel.TargetFieldID]
	if len(raw) == 0 {
		return false
	}
	var opt string
	return json.Unmarshal(raw, &opt) == nil && opt == rel.TargetOptionID
}

func mapPrepareErrorColumn(err error) string {
	var domain *Error
	if !errors.As(err, &domain) {
		return ""
	}
	switch domain.Code {
	case "invalid_title":
		return importColTitle
	case "invalid_owner", "task_fields_only":
		return importColParent
	case "invalid_assignee", "too_many_assignees":
		return importColAssignees
	case "invalid_schedule", "invalid_schedule_date", "invalid_schedule_range", "invalid_estimate_minutes":
		return importColSchedule
	default:
		return ""
	}
}

func checkProspectiveImportRecordAudience(ctx context.Context, access recordAccess, record Record) error {
	if access.admin {
		return nil
	}
	attributes, err := json.Marshal(record.Values)
	if err != nil {
		return err
	}
	var allowed bool
	err = access.tx.QueryRowContext(ctx, `SELECT project_record_audience_allows(tenant_id, project_id,
		NULL::uuid, NULLIF($4, ''), $5::jsonb, visibility_rules, NULLIF($4, ''))
		FROM entity_types WHERE (tenant_id, project_id, id) = ($1, $2, $3)`,
		access.actor.TenantID, access.projectID, record.TypeID, access.memberID(), string(attributes)).Scan(&allowed)
	if err == nil && !allowed {
		return recordAudienceForbidden()
	}
	return err
}

func computeRecordImportPreviewHash(tenantID, projectID, importID string, actor Principal, typeID string,
	configRevision, mappingRevision int64, columns []RecordImportColumn, totalRows, creatableRows, errorRows int,
) (string, error) {
	payload, err := json.Marshal(struct {
		TenantID        string               `json:"tenantId"`
		ProjectID       string               `json:"projectId"`
		ImportID        string               `json:"importId"`
		MemberID        string               `json:"memberId,omitempty"`
		InstallationID  string               `json:"installationId,omitempty"`
		TypeID          string               `json:"typeId"`
		ConfigRevision  int64                `json:"configRevision"`
		MappingRevision int64                `json:"mappingRevision"`
		Columns         []RecordImportColumn `json:"columns"`
		TotalRows       int                  `json:"totalRows"`
		CreatableRows   int                  `json:"creatableRows"`
		ErrorRows       int                  `json:"errorRows"`
	}{
		TenantID:        tenantID,
		ProjectID:       projectID,
		ImportID:        importID,
		MemberID:        actor.MemberID,
		InstallationID:  actor.InstallationID,
		TypeID:          typeID,
		ConfigRevision:  configRevision,
		MappingRevision: mappingRevision,
		Columns:         columns,
		TotalRows:       totalRows,
		CreatableRows:   creatableRows,
		ErrorRows:       errorRows,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(payload)
	return hex.EncodeToString(sum[:]), nil
}

func (s *Store) PreviewRecordImport(ctx context.Context, actor Principal, projectID, importID string) (RecordImportPreviewResult, error) {
	if actor.automation != nil {
		return RecordImportPreviewResult{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(projectID) {
		return RecordImportPreviewResult{}, missing("project_not_found", "项目不存在或无法访问")
	}

	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return RecordImportPreviewResult{}, err
	}
	defer tx.Rollback()

	revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
	if err != nil {
		return RecordImportPreviewResult{}, err
	}
	if revision == 0 {
		return RecordImportPreviewResult{}, conflict("project_unpublished", "项目尚未发布工作项配置")
	}
	row, err := loadRecordImportSessionRow(ctx, tx, actor.TenantID, projectID, importID, true)
	if err != nil {
		return RecordImportPreviewResult{}, err
	}
	if !sessionActorMatches(actor, row.actorMemberID, row.actorInstallationID) {
		return RecordImportPreviewResult{}, recordImportNotFound()
	}
	if row.session.Status != RecordImportStatusPending || row.session.QueuedAt != nil {
		return RecordImportPreviewResult{}, recordImportNotEditable()
	}

	access, err := loadRecordAccess(ctx, tx, actor, projectID)
	if err != nil {
		return RecordImportPreviewResult{}, err
	}
	if _, _, err := access.loadCreatableRecordType(ctx, row.session.TypeID, false); err != nil {
		return RecordImportPreviewResult{}, err
	}
	schema, err := loadRecordImportSchemaContext(ctx, access, revision, row.session.TypeID)
	if err != nil {
		return RecordImportPreviewResult{}, err
	}

	columns := evaluateRecordImportColumnMappings(schema, row.session.Columns)
	columnErrors := make([]RecordImportColumn, 0)
	for _, col := range columns {
		if col.Status == "error" {
			columnErrors = append(columnErrors, col)
		}
	}

	members, err := loadRecordImportMemberDirectory(ctx, tx, actor.TenantID, projectID)
	if err != nil {
		return RecordImportPreviewResult{}, err
	}
	checker := newRecordImportPreviewChecker(tx, access)
	selfHierarchyRel := schema.selfHierarchyRelation()

	type fetchedImportRow struct {
		rowNumber int
		rowIndex  int
		rawCells  []string
	}

	rowNumbers := make([]int, 0, row.session.TotalRows)
	parentRowRefs := make(map[int]int)
	existingParentDepths := make(map[int]int)
	hasOwnErrors := make(map[int]bool)
	rowErrorsByRow := make(map[int][]RecordImportRowError)
	// Track projected incoming/outgoing links to existing records across rows for SourceMax/TargetMax checks.
	batchPeerLinkCounts := make(map[string]int)

	lastRowIndex := 0
	for {
		batch, err := queryRows(ctx, tx, func(r scanner) (fetchedImportRow, error) {
			var item fetchedImportRow
			var rawJSON []byte
			if err := r.Scan(&item.rowNumber, &item.rowIndex, &rawJSON); err != nil {
				return fetchedImportRow{}, err
			}
			if err := json.Unmarshal(rawJSON, &item.rawCells); err != nil {
				return fetchedImportRow{}, err
			}
			return item, nil
		}, `SELECT row_number, row_index, raw_cells
			FROM record_import_rows
			WHERE tenant_id = $1 AND project_id = $2 AND import_id = $3::uuid AND row_index > $4
			ORDER BY row_index ASC
			LIMIT $5`, actor.TenantID, projectID, importID, lastRowIndex, recordImportReadBatchSize)
		if err != nil {
			return RecordImportPreviewResult{}, err
		}
		if len(batch) == 0 {
			break
		}
		for _, item := range batch {
			lastRowIndex = item.rowIndex
			rowNumbers = append(rowNumbers, item.rowNumber)

			parsed := parseImportRow(schema, columns, members, item.rowNumber, item.rawCells)
			if parsed.parentRowRef != 0 {
				parentRowRefs[item.rowNumber] = parsed.parentRowRef
			}

			var matchedHierarchyRel *Relation
			var pendingPeerCountKeys []string
			if parsed.parentRecordID != "" {
				parentRec, visible, err := checker.loadVisibleLocalRecord(ctx, parsed.parentRecordID)
				if err != nil {
					return RecordImportPreviewResult{}, err
				}
				if !visible {
					parsed.addError(importColParent, "record_not_found", "工作项不存在或无法访问")
				} else if schema.kind.IsTask {
					parentDepth, err := checker.hierarchyAncestorDepth(ctx, parentRec.ID, true)
					if err != nil {
						return RecordImportPreviewResult{}, err
					}
					if parentDepth+1 > maxRecordHierarchyDepth {
						parsed.addError(importColParent, "record_hierarchy_too_deep", "父子关系最多支持 10 层父子链接")
					} else {
						existingParentDepths[item.rowNumber] = parentDepth + 1
					}
				} else {
					for i := range schema.hierarchyRelations {
						if schema.hierarchyRelations[i].SourceTypeID == parentRec.TypeID {
							relCopy := schema.hierarchyRelations[i]
							matchedHierarchyRel = &relCopy
							break
						}
					}
					if matchedHierarchyRel == nil {
						parsed.addError(importColParent, "invalid_hierarchy_parent_type", "父工作项类型不符合当前类型的层级关系配置")
					} else {
						parentDepth, err := checker.hierarchyAncestorDepth(ctx, parentRec.ID, false)
						if err != nil {
							return RecordImportPreviewResult{}, err
						}
						if parentDepth+1 > maxRecordHierarchyDepth {
							parsed.addError(importColParent, "record_hierarchy_too_deep", "父子关系最多支持 10 层父子链接")
						} else {
							existingParentDepths[item.rowNumber] = parentDepth + 1
						}
						if matchedHierarchyRel.SourceMax != nil {
							existing, err := checker.existingRelationCount(ctx, matchedHierarchyRel.ID, "source", parentRec.ID)
							if err != nil {
								return RecordImportPreviewResult{}, err
							}
							countKey := matchedHierarchyRel.ID + ":source:" + parentRec.ID
							if existing+batchPeerLinkCounts[countKey]+1 > *matchedHierarchyRel.SourceMax {
								parsed.addError(importColParent, "relation_limit", "此关系的关联数量已达到上限")
							} else {
								pendingPeerCountKeys = append(pendingPeerCountKeys, countKey)
							}
						}
						parsed.input.InitialLinks = append(parsed.input.InitialLinks, CreateRecordInitialLink{
							RelationID: matchedHierarchyRel.ID,
							Direction:  "reverse",
							RecordID:   parentRec.ID,
						})
					}
				}
			}

			// Validate intra-project relations.
			rowRelCounts := make(map[string]int)
			for _, link := range parsed.relations {
				rowRelKey := link.Relation.ID + ":" + link.Direction
				rowRelCounts[rowRelKey]++
				if link.Direction == "forward" && link.Relation.SourceMax != nil && rowRelCounts[rowRelKey] > *link.Relation.SourceMax {
					parsed.addError(link.ColumnID, "relation_limit", "此关系的关联数量已达到上限")
					continue
				}
				if link.Direction == "reverse" && link.Relation.TargetMax != nil && rowRelCounts[rowRelKey] > *link.Relation.TargetMax {
					parsed.addError(link.ColumnID, "relation_limit", "此关系的关联数量已达到上限")
					continue
				}
				peerRec, visible, err := checker.loadVisibleLocalRecord(ctx, link.TargetRecordID)
				if err != nil {
					return RecordImportPreviewResult{}, err
				}
				if !visible {
					parsed.addError(link.ColumnID, "record_not_found", "工作项不存在或无法访问")
					continue
				}
				if link.Direction == "forward" {
					if peerRec.TypeID != link.Relation.TargetTypeID {
						parsed.addError(link.ColumnID, "invalid_link_type", "工作项类型与关系定义不匹配")
						continue
					}
					if !checkRelationTargetFilterMatch(peerRec.Values, link.Relation) {
						parsed.addError(link.ColumnID, "invalid_link_category", "目标工作项的分类与关系定义不匹配")
						continue
					}
					if link.Relation.TargetMax != nil {
						existing, err := checker.existingRelationCount(ctx, link.Relation.ID, "target", peerRec.ID)
						if err != nil {
							return RecordImportPreviewResult{}, err
						}
						countKey := link.Relation.ID + ":target:" + peerRec.ID
						if existing+batchPeerLinkCounts[countKey]+1 > *link.Relation.TargetMax {
							parsed.addError(link.ColumnID, "relation_limit", "此关系的关联数量已达到上限")
						} else {
							pendingPeerCountKeys = append(pendingPeerCountKeys, countKey)
						}
					}
				} else {
					if peerRec.TypeID != link.Relation.SourceTypeID {
						parsed.addError(link.ColumnID, "invalid_link_type", "工作项类型与关系定义不匹配")
						continue
					}
					if link.Relation.SourceMax != nil {
						existing, err := checker.existingRelationCount(ctx, link.Relation.ID, "source", peerRec.ID)
						if err != nil {
							return RecordImportPreviewResult{}, err
						}
						countKey := link.Relation.ID + ":source:" + peerRec.ID
						if existing+batchPeerLinkCounts[countKey]+1 > *link.Relation.SourceMax {
							parsed.addError(link.ColumnID, "relation_limit", "此关系的关联数量已达到上限")
						} else {
							pendingPeerCountKeys = append(pendingPeerCountKeys, countKey)
						}
					}
				}
			}

			// Validate cross-space field targets (visibility + endpoint type).
			for _, csLink := range parsed.crossSpaceLinks {
				if err := checker.validateCrossSpaceTarget(ctx, csLink); err != nil {
					var domain *Error
					if !errors.As(err, &domain) || domain.Status < 400 || domain.Status >= 500 {
						return RecordImportPreviewResult{}, err
					}
					parsed.addErr(csLink.ColumnID, err)
				}
			}

			// Check required title and required fields with column-level attribution.
			if !parsed.erroredColumns[importColTitle] && parsed.input.Title == "" {
				parsed.addError(importColTitle, "invalid_title", "标题应为 1 至 200 个字符")
			}
			mergedValues := applyImportFieldDefaults(parsed.input.Values, schema.kind)
			checkImportRequiredFields(schema, mergedValues, &parsed)

			// Check target filter rules where the new work item is the target endpoint.
			if matchedHierarchyRel != nil && !checkRelationTargetFilterMatch(mergedValues, *matchedHierarchyRel) {
				parsed.addError(importColParent, "invalid_link_category", "目标工作项的分类与关系定义不匹配")
			}
			if parsed.parentRowRef != 0 && selfHierarchyRel != nil && !checkRelationTargetFilterMatch(mergedValues, *selfHierarchyRel) {
				parsed.addError(importColParent, "invalid_link_category", "目标工作项的分类与关系定义不匹配")
			}
			for _, link := range parsed.relations {
				if link.Direction == "reverse" && !parsed.erroredColumns[link.ColumnID] && !checkRelationTargetFilterMatch(mergedValues, link.Relation) {
					parsed.addError(link.ColumnID, "invalid_link_category", "目标工作项的分类与关系定义不匹配")
				}
			}

			// Run the exact shared CreateRecord normalization + preparation pipeline.
			if len(parsed.errors) == 0 {
				normalized, err := normalizeCreateRecordInput(actor, projectID, parsed.input)
				if err != nil {
					var domain *Error
					if !errors.As(err, &domain) || domain.Status < 400 || domain.Status >= 500 {
						return RecordImportPreviewResult{}, err
					}
					parsed.addErr(mapPrepareErrorColumn(err), err)
				} else {
					creation, err := prepareRecordCreation(ctx, tx, access, actor, projectID, revision, normalized, false)
					if err != nil {
						var domain *Error
						if !errors.As(err, &domain) || domain.Status < 400 || domain.Status >= 500 {
							return RecordImportPreviewResult{}, err
						}
						parsed.addErr(mapPrepareErrorColumn(err), err)
					} else if !access.admin && len(schema.kind.VisibilityRules) > 0 {
						if err := checkProspectiveImportRecordAudience(ctx, access, creation.Record); err != nil {
							var domain *Error
							if !errors.As(err, &domain) || domain.Status < 400 || domain.Status >= 500 {
								return RecordImportPreviewResult{}, err
							}
							parsed.addErr("", err)
						}
					}
				}
			}

			if len(parsed.errors) > 0 {
				hasOwnErrors[item.rowNumber] = true
				rowErrorsByRow[item.rowNumber] = parsed.errors
			} else {
				for _, key := range pendingPeerCountKeys {
					batchPeerLinkCounts[key]++
				}
			}
		}
		if len(batch) < recordImportReadBatchSize {
			break
		}
	}

	// Validate #rowNumber parent references, cycles, depth, and cascading parent errors.
	var selfSourceMax *int
	if selfHierarchyRel != nil {
		selfSourceMax = selfHierarchyRel.SourceMax
	}
	parentGraph := validateRecordImportParentGraph(recordImportParentGraphInput{
		RowNumbers:           rowNumbers,
		ParentRowRefs:        parentRowRefs,
		ExistingParentDepths: existingParentDepths,
		HasOwnErrors:         hasOwnErrors,
		AllowSelfRowParent:   schema.kind.IsTask || selfHierarchyRel != nil,
		SelfParentSourceMax:  selfSourceMax,
		MaxDepth:             maxRecordHierarchyDepth,
	})
	for r, errs := range parentGraph.Errors {
		rowErrorsByRow[r] = append(rowErrorsByRow[r], errs...)
	}

	// Build deterministic rowErrors list and persist per-row preview state in batches.
	allRowErrors := make([]RecordImportRowError, 0)
	validRows := 0
	errorRows := 0
	updates := make([]previewRowUpdatePayload, 0, recordImportInsertBatchSize)
	for _, r := range rowNumbers {
		errs := rowErrorsByRow[r]
		rowValid := len(errs) == 0 && len(columnErrors) == 0
		if len(errs) > 0 {
			allRowErrors = append(allRowErrors, errs...)
		}
		if rowValid {
			validRows++
		} else {
			errorRows++
		}
		updates = append(updates, previewRowUpdatePayload{
			RowNumber:       r,
			PreviewValid:    rowValid,
			PreviewErrors:   errs,
			ParentRowNumber: parentGraph.ValidRowLinks[r],
		})
		if len(updates) >= recordImportInsertBatchSize {
			if err := updateRecordImportRowPreviewBatch(ctx, tx, actor.TenantID, projectID, importID, updates); err != nil {
				return RecordImportPreviewResult{}, err
			}
			updates = updates[:0]
		}
	}
	if err := updateRecordImportRowPreviewBatch(ctx, tx, actor.TenantID, projectID, importID, updates); err != nil {
		return RecordImportPreviewResult{}, err
	}

	var previewHash string
	if len(columnErrors) == 0 && validRows > 0 {
		previewHash, err = computeRecordImportPreviewHash(
			actor.TenantID, projectID, importID, actor, row.session.TypeID,
			revision, row.session.MappingRevision, columns, len(rowNumbers), validRows, errorRows,
		)
		if err != nil {
			return RecordImportPreviewResult{}, err
		}
	}

	columnsJSON, err := json.Marshal(columns)
	if err != nil {
		return RecordImportPreviewResult{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE record_import_sessions
		SET columns = $4::jsonb,
			valid_rows = $5,
			error_rows = $6,
			preview_hash = NULLIF($7, ''),
			preview_config_revision = $8,
			preview_mapping_revision = $9,
			previewed_at = clock_timestamp(),
			updated_at = GREATEST(updated_at, clock_timestamp())
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid`,
		actor.TenantID, projectID, importID, string(columnsJSON), validRows, errorRows,
		previewHash, revision, row.session.MappingRevision); err != nil {
		return RecordImportPreviewResult{}, err
	}
	if err := tx.Commit(); err != nil {
		return RecordImportPreviewResult{}, err
	}

	return RecordImportPreviewResult{
		ImportID:        importID,
		ConfigRevision:  revision,
		MappingRevision: row.session.MappingRevision,
		TotalRows:       len(rowNumbers),
		CreatableRows:   validRows,
		ErrorRows:       errorRows,
		Columns:         columns,
		ColumnErrors:    columnErrors,
		RowErrors:       allRowErrors,
		PreviewHash:     previewHash,
	}, nil
}

// CleanupExpiredRecordImports deletes expired import sessions (and cascaded rows).
func (s *Store) CleanupExpiredRecordImports(ctx context.Context) (int64, error) {
	result, err := s.db.ExecContext(ctx, `DELETE FROM record_import_sessions WHERE expires_at <= clock_timestamp()`)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}
