package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
)

// A member-valued field is descriptive data. Only newly referenced members
// are checked against the current project directory.
func collectNewFieldMembers(target map[string]struct{}, field Field, before, after json.RawMessage) {
	if field.Kind == compoundFieldKind {
		previous := compoundFieldMemberCounts(field, before)
		for reference, count := range compoundFieldMemberCounts(field, after) {
			if count > previous[reference] {
				target[reference.memberID] = struct{}{}
			}
		}
		return
	}
	newMembers := memberFieldValues(field, after)
	if len(newMembers) == 0 {
		return
	}
	previousMembers := make(map[string]bool)
	for _, id := range memberFieldValues(field, before) {
		previousMembers[id] = true
	}
	for _, id := range newMembers {
		if !previousMembers[id] {
			target[id] = struct{}{}
		}
	}
}

func validateNewFieldMembers(ctx context.Context, tx *sql.Tx, tenantID, projectID string, members map[string]struct{}) error {
	if len(members) == 0 {
		return nil
	}
	var count int
	err := tx.QueryRowContext(ctx, `SELECT count(*) FROM project_members pm
		JOIN tenant_members member ON (member.tenant_id, member.id) = (pm.tenant_id, pm.member_id)
		WHERE (pm.tenant_id, pm.project_id) = ($1, $2) AND pm.member_id = ANY($3::text[])
		AND member.disabled_at IS NULL`, tenantID, projectID, slices.Collect(maps.Keys(members))).Scan(&count)
	if err != nil {
		return err
	}
	if count != len(members) {
		return invalid("invalid_member_reference", "人员字段新引用的人员必须是当前项目的有效成员")
	}
	return nil
}
