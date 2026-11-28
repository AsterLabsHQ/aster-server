package store

import (
	"context"
	"database/sql"
	"strings"
	"time"
	_ "time/tzdata" // Deployments can resolve space time zones without system zoneinfo.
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

func (s *Store) UpdateSpaceSettings(ctx context.Context, actor Principal, spaceID string, input UpdateSpaceSettingsInput) (SpaceSettings, error) {
	input.Name = strings.TrimSpace(input.Name)
	input.BaseTimeZone = strings.TrimSpace(input.BaseTimeZone)
	if input.ExpectedRevision < 1 {
		return SpaceSettings{}, invalid("invalid_revision", "须提供当前空间信息修订号")
	}
	if !configText(input.Name, 120) {
		return SpaceSettings{}, invalid("invalid_space_name", "空间名称须为 1 至 120 字")
	}
	switch input.IconKey {
	case "", "building", "code", "film", "layers", "rocket", "shapes":
	default:
		return SpaceSettings{}, invalid("invalid_space_icon", "请选择支持的空间图标")
	}
	if !validAutomationTimeZone(input.BaseTimeZone) {
		return SpaceSettings{}, invalid("invalid_space_time_zone", "请选择有效的 IANA 基准时区")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return SpaceSettings{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return SpaceSettings{}, err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
		return SpaceSettings{}, err
	}
	before, err := loadSpaceSettings(ctx, tx, actor.TenantID, spaceID)
	if err != nil {
		return SpaceSettings{}, err
	}
	if before.Revision != input.ExpectedRevision {
		return SpaceSettings{}, conflict("stale_space_settings_revision", "空间信息已更新，请刷新后重试")
	}
	after := SpaceSettings{
		SpaceID: spaceID, Name: input.Name, IconKey: input.IconKey, BaseTimeZone: input.BaseTimeZone,
		ShowLateNodes: input.ShowLateNodes, Revision: before.Revision + 1,
	}
	fields := changedSpaceSettingsFields(before, after)
	if len(fields) == 0 {
		return before, tx.Commit()
	}
	if _, err := tx.ExecContext(ctx, `UPDATE spaces SET name = $3, icon_key = $4, base_time_zone = $5,
		show_late_nodes = $6, settings_revision = $7 WHERE (tenant_id, id) = ($1, $2)`,
		actor.TenantID, spaceID, after.Name, after.IconKey, after.BaseTimeZone, after.ShowLateNodes, after.Revision); err != nil {
		return SpaceSettings{}, err
	}
	resource := eventResource{Type: "space_settings", ID: spaceID, Revision: after.Revision}
	data := map[string]any{"revision": after.Revision, "changedFields": fields}
	audit := map[string]any{"before": before, "after": after, "changedFields": fields}
	if err := appendSpaceConfigEvent(ctx, tx, actor, spaceID, "space.settings_updated", resource, nil,
		time.Now().UTC(), data, audit); err != nil {
		return SpaceSettings{}, err
	}
	return after, tx.Commit()
}

func loadSpaceSettings(ctx context.Context, tx *sql.Tx, tenantID, spaceID string) (SpaceSettings, error) {
	settings := SpaceSettings{SpaceID: spaceID}
	err := tx.QueryRowContext(ctx, `SELECT name, icon_key, base_time_zone, show_late_nodes, settings_revision
		FROM spaces WHERE (tenant_id, id) = ($1, $2)`, tenantID, spaceID).
		Scan(&settings.Name, &settings.IconKey, &settings.BaseTimeZone, &settings.ShowLateNodes, &settings.Revision)
	return settings, err
}

func changedSpaceSettingsFields(before, after SpaceSettings) []string {
	var fields []string
	if before.Name != after.Name {
		fields = append(fields, "name")
	}
	if before.IconKey != after.IconKey {
		fields = append(fields, "iconKey")
	}
	if before.BaseTimeZone != after.BaseTimeZone {
		fields = append(fields, "baseTimeZone")
	}
	if before.ShowLateNodes != after.ShowLateNodes {
		fields = append(fields, "showLateNodes")
	}
	return fields
}
