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
	rawScope, err := json.Marshal([]string{"record_presets", actor.TenantID(), actor.MemberID(), projectID, query.TypeID})
	if err != nil {
		return 0, recordPresetCursor{}, err
	}
	scope := recordQueryChecksum(rawScope)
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
	expected, err := encodeRecordPresetCursor(scope, pos.SortKey, pos.ID)
	if err != nil || expected != query.Cursor {
		return 0, recordPresetCursor{}, invalidCursor
	}
	return limit, pos, nil
}

func encodeRecordPresetCursor(scope, sortKey, id string) (string, error) {
	encoded, err := json.Marshal(recordPresetCursor{Scope: scope, SortKey: sortKey, ID: id})
	return base64.RawURLEncoding.EncodeToString(encoded), err
}

const presetReadSQL = `
	FROM record_presets p
	JOIN entity_types kind ON (kind.tenant_id, kind.project_id, kind.id) = (p.tenant_id, p.project_id, p.type_id)
	WHERE (p.tenant_id, p.project_id) = ($1, $2)
	  AND ($4::boolean OR cardinality(kind.read_group_ids) = 0 OR `

func (s *projectReader) ListRecordPresets(ctx context.Context, actor workitemmodel.Actor, projectID string, query workitemquery.RecordPresetListQuery) (workitemquery.RecordPresetPage, error) {
	if err := workitemmodel.RequirePresetMember(actor); err != nil {
		return workitemquery.RecordPresetPage{}, err
	}
	limit, cursor, err := parseRecordPresetPagination(query, actor, projectID)
	if err != nil {
		return workitemquery.RecordPresetPage{}, err
	}
	page := workitemquery.RecordPresetPage{Items: []workitemquery.RecordPresetSummary{}}
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, err := s.presets(ctx, tx, actor, projectID)
		if err != nil || !access.Configured {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT `+workitemtx.RecordPresetSummaryColumns+`, lower(p.name)`+presetReadSQL+
			authzsql.ActivePermissionGroup(
				authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"),
				authzsql.Param(3), authzsql.GroupIDsColumn(authzsql.Table("kind")),
			)+`)
			  AND ($5::text = '' OR p.type_id = $5)
			  AND ($6::uuid IS NULL OR (lower(p.name) COLLATE "C", p.id) > ($7::text COLLATE "C", $6::uuid))
			ORDER BY lower(p.name) COLLATE "C", p.id
			LIMIT $8`,
			actor.TenantID(), projectID, access.MemberID, access.Admin, query.TypeID,
			sql.NullString{String: cursor.ID, Valid: cursor.ID != ""}, cursor.SortKey, limit+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		var lastSortKey string
		for rows.Next() {
			if len(page.Items) == limit {
				page.NextCursor, err = encodeRecordPresetCursor(cursor.Scope, lastSortKey, page.Items[limit-1].ID)
				if err != nil {
					return err
				}
				break
			}
			var item workitemquery.RecordPresetSummary
			if err := rows.Scan(
				&item.ID, &item.TypeID, &item.Name, &item.Description, &item.Title,
				&item.Revision, &item.CreatedBy, &item.CreatedAt, &item.UpdatedAt, &lastSortKey,
			); err != nil {
				return err
			}
			item.CreatedAt, item.UpdatedAt = item.CreatedAt.UTC(), item.UpdatedAt.UTC()
			page.Items = append(page.Items, item)
		}
		return rows.Err()
	})
	if err != nil {
		return workitemquery.RecordPresetPage{}, err
	}
	return page, nil
}

func (s *projectReader) GetRecordPreset(ctx context.Context, actor workitemmodel.Actor, projectID, presetID string) (workitemmodel.RecordPreset, error) {
	if err := workitemmodel.RequirePresetMember(actor); err != nil {
		return workitemmodel.RecordPreset{}, err
	}
	var result workitemmodel.RecordPreset
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		access, err := s.presets(ctx, tx, actor, projectID)
		if err != nil {
			return err
		}
		if !access.Configured || !workitemmodel.ValidWorkItemID(presetID) {
			return errs.NotFound("record_preset_not_found", "工作项预设不存在或无法访问")
		}
		item, err := workitemtx.ScanRecordPreset(tx.QueryRowContext(ctx, `SELECT `+workitemtx.RecordPresetColumns+presetReadSQL+
			authzsql.ActivePermissionGroup(
				authzsql.Ref("kind.tenant_id"), authzsql.Ref("kind.project_id"),
				authzsql.Param(3), authzsql.GroupIDsColumn(authzsql.Table("kind")),
			)+`) AND p.id = $5::uuid`,
			actor.TenantID(), projectID, access.MemberID, access.Admin, presetID))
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
