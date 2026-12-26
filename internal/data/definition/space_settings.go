package definition

import (
	"context"
	"database/sql"
	"strings"
	"time"
	_ "time/tzdata"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
)

func (s *Service) SpaceSettings(ctx context.Context, actor definitionbiz.Actor, spaceID string) (definitionbiz.SpaceSettings, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.SpaceSettings, error) {
		if _, err := spaceAccess(ctx, tx, actor, spaceID, false); err != nil {
			return definitionbiz.SpaceSettings{}, err
		}
		return loadSpaceSettings(ctx, tx, actor.TenantID(), spaceID)
	})
}

func (s *Service) UpdateSpaceSettings(ctx context.Context, actor definitionbiz.Actor, spaceID string, input definitionbiz.UpdateSpaceSettingsInput) (definitionbiz.SpaceSettings, error) {
	input.Name = strings.TrimSpace(input.Name)
	input.BaseTimeZone = strings.TrimSpace(input.BaseTimeZone)
	if input.ExpectedRevision < 1 {
		return definitionbiz.SpaceSettings{}, invalid("invalid_revision", "须提供当前空间信息修订号")
	}
	if !configText(input.Name, 120) {
		return definitionbiz.SpaceSettings{}, invalid("invalid_space_name", "空间名称须为 1 至 120 字")
	}
	switch input.IconKey {
	case "", "building", "code", "film", "layers", "rocket", "shapes":
	default:
		return definitionbiz.SpaceSettings{}, invalid("invalid_space_icon", "请选择支持的空间图标")
	}
	if !validSpaceTimeZone(input.BaseTimeZone) {
		return definitionbiz.SpaceSettings{}, invalid("invalid_space_time_zone", "请选择有效的 IANA 基准时区")
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.SpaceSettings, error) {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return definitionbiz.SpaceSettings{}, err
		}
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, true); err != nil {
			return definitionbiz.SpaceSettings{}, err
		}
		before, err := loadSpaceSettings(ctx, tx, actor.TenantID(), spaceID)
		if err != nil {
			return definitionbiz.SpaceSettings{}, err
		}
		if before.Revision != input.ExpectedRevision {
			return definitionbiz.SpaceSettings{}, conflict("stale_space_settings_revision", "空间信息已更新，请刷新后重试")
		}
		after := definitionbiz.SpaceSettings{
			SpaceID: spaceID, Name: input.Name, IconKey: input.IconKey, BaseTimeZone: input.BaseTimeZone,
			ShowLateNodes: input.ShowLateNodes, Revision: before.Revision + 1,
		}
		fields := changedSpaceSettingsFields(before, after)
		if len(fields) == 0 {
			return before, nil
		}
		if _, err := tx.ExecContext(ctx, `UPDATE spaces SET name = $3, icon_key = $4, base_time_zone = $5,
			show_late_nodes = $6, settings_revision = $7 WHERE (tenant_id, id) = ($1, $2)`,
			actor.TenantID(), spaceID, after.Name, after.IconKey, after.BaseTimeZone, after.ShowLateNodes, after.Revision); err != nil {
			return definitionbiz.SpaceSettings{}, err
		}
		resource := eventResource{Type: "space_settings", ID: spaceID, Revision: after.Revision, Name: after.Name}
		data := map[string]any{"revision": after.Revision, "changedFields": fields}
		audit := map[string]any{"before": before, "after": after, "changedFields": fields}
		if err := appendSpaceEvent(ctx, tx, actor, spaceID, "space.settings_updated", resource,
			s.clock.Now(), data, audit); err != nil {
			return definitionbiz.SpaceSettings{}, err
		}
		return after, nil
	})
}

func loadSpaceSettings(ctx context.Context, tx *sql.Tx, tenantID, spaceID string) (definitionbiz.SpaceSettings, error) {
	settings := definitionbiz.SpaceSettings{SpaceID: spaceID}
	err := tx.QueryRowContext(ctx, `SELECT name, icon_key, base_time_zone, show_late_nodes, settings_revision
		FROM spaces WHERE (tenant_id, id) = ($1, $2)`, tenantID, spaceID).
		Scan(&settings.Name, &settings.IconKey, &settings.BaseTimeZone, &settings.ShowLateNodes, &settings.Revision)
	if err != nil {
		return definitionbiz.SpaceSettings{}, err
	}
	return settings, nil
}

func changedSpaceSettingsFields(before, after definitionbiz.SpaceSettings) []string {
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

func validSpaceTimeZone(name string) bool {
	if name == "" || name == "Local" || name == "posixrules" || len(name) > 128 ||
		strings.HasPrefix(name, "posix/") || strings.HasPrefix(name, "right/") {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}
