package importexport

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"path"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"ones.local/backend/internal/importexportkit"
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
	Manifest     *MediaManifest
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
	Versions               []importexportkit.ImportVersion `json:"versions,omitempty"`
	ID                     string                          `json:"id"`
	ProjectID              string                          `json:"projectId"`
	TypeID                 string                          `json:"typeId"`
	SourceFormat           string                          `json:"sourceFormat"`
	FileFormat             string                          `json:"fileFormat"`
	date1904               bool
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
	session              RecordImportSession
	actorMemberID        string
	actorApplicationID   string
	actorInstallationID  string
	actorScopes          []string
	actorAuthorizationID sql.NullInt64
	actorRequestID       string
	applyConfigRevision  *int64
	applyIdempotencyKey  string
	applyRequestHash     []byte
	attempts             int
}

type stagedImportRow struct {
	UploadID     string   `json:"media_upload_id,omitempty"`
	RelativePath string   `json:"relative_path,omitempty"`
	Description  *string  `json:"version_description,omitempty"`
	RowNumber    int      `json:"row_number"`
	RowIndex     int      `json:"row_index"`
	RawCells     []string `json:"raw_cells"`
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

func sessionActorMatches(actor Actor, memberID, installationID string) bool {
	if actor.IsApplication() {
		return installationID != "" && installationID == actor.InstallationID()
	}
	return memberID != "" && memberID == actor.MemberID()
}

const recordImportSessionColumns = `id::text, project_id, type_id, source_format, file_format, file_name, source_date_1904,
	header_mode, header_rows, columns, mapping_revision, status,
	total_rows, valid_rows, error_rows, created_rows, failed_rows, skipped_rows,
	COALESCE(preview_hash, ''), preview_config_revision, preview_mapping_revision, previewed_at,
	queued_at, started_at, finished_at, canceled_at, COALESCE(error_code, ''),
	created_at, updated_at, expires_at,
	COALESCE(actor_member_id, ''), COALESCE(actor_application_id, ''), COALESCE(actor_installation_id, ''),
	to_jsonb(actor_scopes), actor_authorization_id, actor_request_id, apply_config_revision, COALESCE(apply_idempotency_key, ''), apply_request_hash, attempts`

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
		&out.session.date1904,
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
		&out.actorAuthorizationID,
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
	const query = `SELECT ` + recordImportSessionColumns + `
		FROM record_import_sessions
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid AND expires_at > clock_timestamp()`
	var result *sql.Row
	if forUpdate {
		result = tx.QueryRowContext(ctx, query+` FOR UPDATE`, tenantID, projectID, importID)
	} else {
		result = tx.QueryRowContext(ctx, query, tenantID, projectID, importID)
	}
	row, err := scanRecordImportSessionRow(result)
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
		(tenant_id, project_id, import_id, row_number, row_index, raw_cells, media_upload_id, relative_path, version_description)
		SELECT $1, $2, $3::uuid, v.row_number, v.row_index, v.raw_cells, v.media_upload_id, v.relative_path, v.version_description
		FROM jsonb_to_recordset($4::jsonb) AS v(
			row_number integer,
			row_index integer,
			raw_cells jsonb, media_upload_id uuid, relative_path text, version_description text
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

func (s *Service) CreateRecordImport(ctx context.Context, actor Actor, projectID string, input CreateRecordImportInput) (RecordImportSession, error) {
	if err := s.collaborators.RejectAutomationExecution(ctx, actor); err != nil {
		return RecordImportSession{}, err
	}
	if !configIdentifier.MatchString(projectID) {
		return RecordImportSession{}, missing("project_not_found", "项目不存在或无法访问")
	}
	if input.Manifest != nil {
		input.TypeID = input.Manifest.TypeID
		input.SourceFormat = RecordImportSourceMedia
	}
	if !configIdentifier.MatchString(input.TypeID) {
		if input.Manifest != nil {
			return RecordImportSession{}, invalidManifest(0, "类型标识无效")
		}
		return RecordImportSession{}, invalid("unknown_type", "请选择当前项目的工作项类型")
	}
	source, err := resolveRecordImportSource(input.SourceFormat)
	if err != nil {
		return RecordImportSession{}, err
	}
	sourceFormat := source.Name()
	fileFormat, fileName := "json", "media-manifest.json"
	if input.Manifest == nil {
		if sourceFormat == RecordImportSourceMedia {
			return RecordImportSession{}, invalidManifest(0, "请直接提交 JSON 清单")
		}
		fileFormat, err = resolveRecordImportFileFormat(input.FileFormat, input.FileName)
		if err != nil {
			return RecordImportSession{}, err
		}
		fileName, err = normalizeRecordImportFileName(input.FileName, fileFormat)
		if err != nil {
			return RecordImportSession{}, err
		}
		if input.Content == nil {
			return RecordImportSession{}, invalid("empty_import_file", "请上传要导入的文件")
		}
	}

	return inTransaction(ctx, s.tx, nil, func(tx *sql.Tx) (RecordImportSession, error) {

		revision, err := s.collaborators.AuthorizeRecordForm(ctx, tx, actor, projectID)
		if err != nil {
			return RecordImportSession{}, err
		}
		if revision == 0 {
			return RecordImportSession{}, conflict("project_unpublished", "项目尚未发布工作项配置")
		}
		access, err := s.collaborators.LoadAccess(ctx, tx, actor, projectID)
		if err != nil {
			return RecordImportSession{}, err
		}
		if err := access.CheckCreatable(ctx, input.TypeID); err != nil {
			return RecordImportSession{}, err
		}
		schema, err := s.loadRecordImportSchemaContext(ctx, actor, access, revision, input.TypeID)
		if err != nil {
			return RecordImportSession{}, err
		}
		if err := checkIncompleteRecordImportLimit(ctx, tx, actor, projectID); err != nil {
			return RecordImportSession{}, err
		}

		var staged []stagedImportRow
		var columns []RecordImportColumn
		if input.Manifest != nil {
			if err := access.CheckMediaCreation(ctx, input.TypeID); err != nil {
				return RecordImportSession{}, err
			}
			columns, staged, err = input.Manifest.compile(schema)
			if err != nil {
				return RecordImportSession{}, err
			}
			if err := checkUploads(ctx, tx, actor, projectID, staged); err != nil {
				return RecordImportSession{}, err
			}
		}
		importID, err := s.ids.NewString()
		if err != nil {
			return RecordImportSession{}, err
		}
		now := s.clock.Now().UTC().Truncate(time.Microsecond)
		expiresAt := now.Add(recordImportSessionTTL)

		var actorMemberID, actorAppID, actorInstallID string
		if actor.IsApplication() {
			actorAppID = actor.ApplicationID()
			actorInstallID = actor.InstallationID()
		} else {
			actorMemberID = actor.MemberID()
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
			actor.TenantID(), projectID, importID, input.TypeID, sourceFormat, fileFormat, fileName,
			RecordImportStatusPending, actorMemberID, actorAppID, actorInstallID, actor.RequestID,
			now, expiresAt); err != nil {
			return RecordImportSession{}, err
		}

		headerMode, headerRows, totalRows := "id", 1, len(staged)
		var date1904 bool
		if input.Manifest != nil {
			for batch := range slices.Chunk(staged, recordImportInsertBatchSize) {
				if err := insertRecordImportRowBatch(ctx, tx, actor.TenantID(), projectID, importID, batch); err != nil {
					return RecordImportSession{}, err
				}
			}
		} else {
			batch := make([]stagedImportRow, 0, recordImportInsertBatchSize)
			rowIndex := 0
			headerMode, headerRows, columns, totalRows, err = parseRecordImportStreamWithSource(ctx, source, schema, fileFormat, input.Content, &date1904, func(rowNumber int, cells []string) error {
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
					if err := insertRecordImportRowBatch(ctx, tx, actor.TenantID(), projectID, importID, batch); err != nil {
						return err
					}
					batch = batch[:0]
				}
				return nil
			})
			if err != nil {
				return RecordImportSession{}, err
			}
			if err := insertRecordImportRowBatch(ctx, tx, actor.TenantID(), projectID, importID, batch); err != nil {
				return RecordImportSession{}, err
			}
		}
		if columns == nil {
			columns = []RecordImportColumn{}
		}
		columnsJSON, err := json.Marshal(columns)
		if err != nil {
			return RecordImportSession{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE record_import_sessions
		SET header_mode = $4, header_rows = $5, columns = $6::jsonb, total_rows = $7, source_date_1904 = $8
		WHERE tenant_id = $1 AND project_id = $2 AND id = $3::uuid`,
			actor.TenantID(), projectID, importID, headerMode, headerRows, string(columnsJSON), totalRows, date1904); err != nil {
			return RecordImportSession{}, err
		}
		return RecordImportSession{
			ID:              importID,
			ProjectID:       projectID,
			TypeID:          input.TypeID,
			SourceFormat:    sourceFormat,
			FileFormat:      fileFormat,
			date1904:        date1904,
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
	})
}

func (s *Service) RecordImport(ctx context.Context, actor Actor, projectID, importID string) (RecordImportSession, error) {
	if err := s.collaborators.RejectAutomationExecution(ctx, actor); err != nil {
		return RecordImportSession{}, err
	}
	if !configIdentifier.MatchString(projectID) {
		return RecordImportSession{}, missing("project_not_found", "项目不存在或无法访问")
	}
	return inTransaction(ctx, s.tx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead}, func(tx *sql.Tx) (RecordImportSession, error) {

		revision, err := s.collaborators.AuthorizeRecordForm(ctx, tx, actor, projectID)
		if err != nil {
			return RecordImportSession{}, err
		}
		access, err := s.collaborators.LoadAccess(ctx, tx, actor, projectID)
		if err != nil {
			return RecordImportSession{}, err
		}
		row, err := loadRecordImportSessionRow(ctx, tx, actor.TenantID(), projectID, importID, false)
		if err != nil {
			return RecordImportSession{}, err
		}
		if !access.Admin && !sessionActorMatches(actor, row.actorMemberID, row.actorInstallationID) {
			return RecordImportSession{}, recordImportNotFound()
		}
		session, _, err := s.projectRecordImportSession(ctx, actor, access, revision, row.session)
		if err != nil {
			return RecordImportSession{}, err
		}
		if session.SourceFormat == RecordImportSourceMedia && session.CreatedRows > 0 {
			session.Versions, err = access.VisibleImportVersions(ctx, session.ID)
		}
		return session, err
	})
}

func (s *Service) UpdateRecordImportMapping(ctx context.Context, actor Actor, projectID, importID string, input UpdateRecordImportMappingInput) (RecordImportSession, error) {
	if err := s.collaborators.RejectAutomationExecution(ctx, actor); err != nil {
		return RecordImportSession{}, err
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

	return inTransaction(ctx, s.tx, nil, func(tx *sql.Tx) (RecordImportSession, error) {

		revision, err := s.collaborators.AuthorizeRecordForm(ctx, tx, actor, projectID)
		if err != nil {
			return RecordImportSession{}, err
		}
		if revision == 0 {
			return RecordImportSession{}, conflict("project_unpublished", "项目尚未发布工作项配置")
		}
		row, err := loadRecordImportSessionRow(ctx, tx, actor.TenantID(), projectID, importID, true)
		if err != nil {
			return RecordImportSession{}, err
		}
		if !sessionActorMatches(actor, row.actorMemberID, row.actorInstallationID) {
			return RecordImportSession{}, recordImportNotFound()
		}
		if row.session.Status != RecordImportStatusPending || row.session.QueuedAt != nil {
			return RecordImportSession{}, recordImportNotEditable()
		}
		if row.session.SourceFormat == RecordImportSourceMedia {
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

		access, err := s.collaborators.LoadAccess(ctx, tx, actor, projectID)
		if err != nil {
			return RecordImportSession{}, err
		}
		if err := access.CheckCreatable(ctx, row.session.TypeID); err != nil {
			return RecordImportSession{}, err
		}
		schema, err := s.loadRecordImportSchemaContext(ctx, actor, access, revision, row.session.TypeID)
		if err != nil {
			return RecordImportSession{}, err
		}

		updatedCols := slices.Clone(row.session.Columns)
		requestedTargets := make(map[int]bool, len(input.Columns))
		for _, item := range input.Columns {
			col := &updatedCols[item.Index]
			if item.Ignored {
				col.Ignored = true
				col.Target = ""
			} else {
				col.Ignored = false
				col.Target = strings.TrimSpace(item.Target)
				requestedTargets[item.Index] = true
			}
		}
		source, err := resolveRecordImportSource(row.session.SourceFormat)
		if err != nil {
			return RecordImportSession{}, err
		}
		evaluated := source.EvaluateMappings(schema, updatedCols)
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
			actor.TenantID(), projectID, importID, string(columnsJSON), nextMappingRevision).Scan(&updatedAt); err != nil {
			return RecordImportSession{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE record_import_rows
		SET preview_valid = NULL, preview_errors = NULL, parent_row_number = NULL
		WHERE tenant_id = $1 AND project_id = $2 AND import_id = $3::uuid`,
			actor.TenantID(), projectID, importID); err != nil {
			return RecordImportSession{}, err
		}

		session := row.session
		session.Columns = projectRecordImportColumns(source, schema, row.session.HeaderMode, evaluated, requestedTargets)
		session.MappingRevision = nextMappingRevision
		session.ValidRows = 0
		session.ErrorRows = 0
		session.PreviewHash = ""
		session.PreviewConfigRevision = nil
		session.PreviewMappingRevision = nil
		session.PreviewedAt = nil
		session.UpdatedAt = updatedAt
		return session, nil
	})
}
