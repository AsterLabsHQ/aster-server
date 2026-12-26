package workitem

import (
	"context"
	"database/sql"
	"encoding/json"

	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
)

// Field visibility must use the same snapshot as the preset and its type.
type PresetAccessReader func(ctx context.Context, tx *sql.Tx, actor workitemmodel.Actor, projectID string) (PresetAccess, error)

type PresetAccess struct {
	MemberID   string
	Admin      bool
	Configured bool
	Project    func(context.Context, workitemmodel.RecordPreset) (workitemmodel.RecordPreset, error)
}

const (
	RecordPresetSummaryColumns = `p.id::text, p.type_id, p.name, p.description, p.title, p.revision,
		p.created_by_member_id, p.created_at, p.updated_at`
	RecordPresetColumns = RecordPresetSummaryColumns + `, p.attributes`
)

func decodePresetValues(raw []byte) (map[string]json.RawMessage, error) {
	var values map[string]json.RawMessage
	if err := json.Unmarshal(raw, &values); err != nil {
		return nil, err
	}
	if values == nil {
		values = map[string]json.RawMessage{}
	}
	return values, nil
}

func ScanRecordPreset(row interface{ Scan(...any) error }, extra ...any) (workitemmodel.RecordPreset, error) {
	var item workitemmodel.RecordPreset
	var rawValues []byte
	columns := []any{
		&item.ID, &item.TypeID, &item.Name, &item.Description, &item.Title,
		&item.Revision, &item.CreatedBy, &item.CreatedAt, &item.UpdatedAt, &rawValues,
	}
	if err := row.Scan(append(columns, extra...)...); err != nil {
		return workitemmodel.RecordPreset{}, err
	}
	item.CreatedAt, item.UpdatedAt = item.CreatedAt.UTC(), item.UpdatedAt.UTC()
	var err error
	item.Values, err = decodePresetValues(rawValues)
	return item, err
}
