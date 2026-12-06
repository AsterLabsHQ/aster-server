package store

import (
	"context"
	"database/sql"
)

type SpaceSettings struct {
	SpaceID       string `json:"spaceId"`
	Name          string `json:"name"`
	IconKey       string `json:"iconKey"`
	BaseTimeZone  string `json:"baseTimeZone"`
	ShowLateNodes bool   `json:"showLateNodes"`
	Revision      int64  `json:"revision"`
}

type UpdateSpaceSettingsInput struct {
	Name             string `json:"name"`
	IconKey          string `json:"iconKey"`
	BaseTimeZone     string `json:"baseTimeZone"`
	ShowLateNodes    bool   `json:"showLateNodes"`
	ExpectedRevision int64  `json:"expectedRevision"`
}

func (s *Store) SpaceSettings(ctx context.Context, actor Principal, spaceID string) (SpaceSettings, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return SpaceSettings{}, err
	}
	defer tx.Rollback()
	if _, err := spaceAccess(ctx, tx, actor, spaceID, false); err != nil {
		return SpaceSettings{}, err
	}
	settings, err := loadSpaceSettings(ctx, tx, actor.TenantID, spaceID)
	if err != nil {
		return SpaceSettings{}, err
	}
	return settings, tx.Commit()
}

func loadSpaceSettings(ctx context.Context, tx *sql.Tx, tenantID, spaceID string) (SpaceSettings, error) {
	settings := SpaceSettings{SpaceID: spaceID}
	err := tx.QueryRowContext(ctx, `SELECT name, icon_key, base_time_zone, show_late_nodes, settings_revision
		FROM spaces WHERE (tenant_id, id) = ($1, $2)`, tenantID, spaceID).
		Scan(&settings.Name, &settings.IconKey, &settings.BaseTimeZone, &settings.ShowLateNodes, &settings.Revision)
	return settings, err
}
