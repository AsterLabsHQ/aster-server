package workitem

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	workitemquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	workitemtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/workitem"
)

type recordPresetCursor struct {
	Scope   string `json:"scope"`
	SortKey string `json:"k"`
	ID      string `json:"id"`
}

func parseRecordPresetPagination(query workitemquery.RecordPresetListQuery, actor workitemmodel.Actor, projectID string) (int, recordPresetCursor, error) {
	if query.TypeID != "" && !workitemquery.ConfigIdentifier.MatchString(query.TypeID) {
		return 0, recordPresetCursor{}, errs.Invalid("invalid_identifier", "工作项类型标识无效")
	}
	limit, err := workitemmodel.RecordPageLimit(query.Limit)
	if err != nil {
		return 0, recordPresetCursor{}, err
	}
	scopeBytes, err := json.Marshal([]string{"record_presets", actor.TenantID(), actor.MemberID(), projectID, query.TypeID})
	if err != nil {
		return 0, recordPresetCursor{}, err
	}
	scope := recordQueryChecksum(scopeBytes)
	if query.Cursor == "" {
		return limit, recordPresetCursor{Scope: scope}, nil
	}
	invalidCursor := errs.Invalid("invalid_cursor", "预设分页标识无效")
	if len(query.Cursor) > workitemquery.MaxRecordPresetCursorBytes {
		return 0, recordPresetCursor{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.Strict().DecodeString(query.Cursor)
	var pos recordPresetCursor
	if err != nil || json.Unmarshal(raw, &pos) != nil || pos.Scope != scope ||
		!workitemmodel.ValidWorkItemID(pos.ID) || pos.SortKey == "" || strings.ContainsRune(pos.SortKey, 0) {
		return 0, recordPresetCursor{}, invalidCursor
	}
	return limit, pos, nil
}

func encodeRecordPresetCursor(scope, sortKey, id string) (string, error) {
	encoded, err := json.Marshal(recordPresetCursor{Scope: scope, SortKey: sortKey, ID: id})
	if err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(encoded), nil
}

// ListRecordPresets lists presets for types the caller can read, ordered by name without field values.
func (s *projectReader) ListRecordPresets(ctx context.Context, actor workitemmodel.Actor, projectID string, query workitemquery.RecordPresetListQuery) (workitemquery.RecordPresetPage, error) {
	if actor.IsApplication() {
		return workitemquery.RecordPresetPage{}, errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	limit, cursor, err := parseRecordPresetPagination(query, actor, projectID)
	if err != nil {
		return workitemquery.RecordPresetPage{}, err
	}
	page := workitemquery.RecordPresetPage{Items: []workitemquery.RecordPresetSummary{}}
	type presetListRow struct {
		summary workitemquery.RecordPresetSummary
		sortKey string
	}
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, err := s.presets(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if !access.Published {
			return nil
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+workitemtx.PresetSummaryColumns+`, lower(p.name)
			FROM record_presets p
			JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (p.tenant_id, p.project_id, p.type_id)
			WHERE (p.tenant_id, p.project_id) = ($1, $2)
			  AND ($5::text = '' OR p.type_id = $5)
			  AND ($4::boolean OR cardinality(kind.read_group_ids) = 0 OR (`+
			authzsql.ActivePermissionGroup(
				authzsql.Column(authzsql.Table("kind"), "tenant_id"),
				authzsql.Column(authzsql.Table("kind"), "project_id"),
				authzsql.Param(3),
				authzsql.GroupIDsColumn(authzsql.Table("kind")),
			)+`))
			  AND ($6::uuid IS NULL OR (lower(p.name) COLLATE "C", p.id) > ($7::text COLLATE "C", $6::uuid))
			ORDER BY lower(p.name) COLLATE "C", p.id
			LIMIT $8`,
			actor.TenantID(), projectID, access.MemberID, access.Admin,
			query.TypeID, sql.NullString{String: cursor.ID, Valid: cursor.ID != ""}, cursor.SortKey, limit+1)
		if err != nil {
			return err
		}
		scanned, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (presetListRow, error) {
			var entry presetListRow
			err := row.Scan(
				&entry.summary.ID, &entry.summary.TypeID, &entry.summary.Name, &entry.summary.Description,
				&entry.summary.Title, &entry.summary.Revision, &entry.summary.CreatedBy,
				&entry.summary.CreatedAt, &entry.summary.UpdatedAt, &entry.sortKey,
			)
			entry.summary.CreatedAt = entry.summary.CreatedAt.UTC()
			entry.summary.UpdatedAt = entry.summary.UpdatedAt.UTC()
			return entry, err
		})
		if err != nil {
			return err
		}
		hasMore := len(scanned) > limit
		if hasMore {
			scanned = scanned[:limit]
		}
		items := make([]workitemquery.RecordPresetSummary, len(scanned))
		for i, entry := range scanned {
			items[i] = entry.summary
		}
		page.Items = items
		if hasMore {
			last := scanned[limit-1]
			page.NextCursor, err = encodeRecordPresetCursor(cursor.Scope, last.sortKey, last.summary.ID)
			if err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return workitemquery.RecordPresetPage{}, err
	}
	return page, nil
}

// GetRecordPreset returns one preset with only the field values the caller can read.
func (s *projectReader) GetRecordPreset(ctx context.Context, actor workitemmodel.Actor, projectID, presetID string) (workitemmodel.RecordPreset, error) {
	if actor.IsApplication() {
		return workitemmodel.RecordPreset{}, errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	var result workitemmodel.RecordPreset
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, err := s.presets(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if !access.Published || !workitemmodel.ValidWorkItemID(presetID) {
			return errs.NotFound("record_preset_not_found", "工作项预设不存在或无法访问")
		}
		item, err := workitemtx.ScanRecordPreset(tx.QueryRowContext(ctx, `SELECT `+workitemtx.PresetColumns+`
			FROM record_presets p
			JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (p.tenant_id, p.project_id, p.type_id)
			WHERE (p.tenant_id, p.project_id, p.id) = ($1, $2, $3::uuid)
			  AND ($5::boolean OR cardinality(kind.read_group_ids) = 0 OR (`+
			authzsql.ActivePermissionGroup(
				authzsql.Column(authzsql.Table("kind"), "tenant_id"),
				authzsql.Column(authzsql.Table("kind"), "project_id"),
				authzsql.Param(4),
				authzsql.GroupIDsColumn(authzsql.Table("kind")),
			)+`))`,
			actor.TenantID(), projectID, presetID, access.MemberID, access.Admin))
		if errors.Is(err, sql.ErrNoRows) {
			return errs.NotFound("record_preset_not_found", "工作项预设不存在或无法访问")
		}
		if err != nil {
			return err
		}
		result, err = access.Project(ctx, item)
		return err
	})
	if err != nil {
		return workitemmodel.RecordPreset{}, err
	}
	return result, nil
}
