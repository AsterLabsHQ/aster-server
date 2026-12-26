package workitem

import (
	"context"
	"database/sql"
	"encoding/json"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

type PresetAccessReader func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string) (PresetAccess, error)

type PresetAccess struct {
	MemberID  string
	Admin     bool
	Published bool
	Project   func(context.Context, workitemmodel.RecordPreset) (workitemmodel.RecordPreset, error)
}

const (
	PresetSummaryColumns = `p.id::text, p.type_id, p.name, p.description, p.title, p.revision,
		p.created_by_member_id, p.created_at, p.updated_at`
	PresetColumns = PresetSummaryColumns + `, p.attributes`
)

func decodePresetValues(raw []byte) (map[string]json.RawMessage, error) {
	values := map[string]json.RawMessage{}
	if len(raw) == 0 {
		return values, nil
	}
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, err
	}
	if values == nil {
		values = map[string]json.RawMessage{}
	}
	return values, nil
}

func ScanRecordPreset[R interface{ Scan(...any) error }](row R, extra ...any) (workitemmodel.RecordPreset, error) {
	var item workitemmodel.RecordPreset
	var rawValues []byte
	dest := []any{
		&item.ID, &item.TypeID, &item.Name, &item.Description, &item.Title,
		&item.Revision, &item.CreatedBy, &item.CreatedAt, &item.UpdatedAt, &rawValues,
	}
	if err := row.Scan(append(dest, extra...)...); err != nil {
		return item, err
	}
	item.CreatedAt, item.UpdatedAt = item.CreatedAt.UTC(), item.UpdatedAt.UTC()
	var err error
	item.Values, err = decodePresetValues(rawValues)
	return item, err
}
