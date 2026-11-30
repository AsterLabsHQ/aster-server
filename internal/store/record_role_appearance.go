package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
)

func effectiveInactiveRecordRoleIDs(kind ProjectWorkItemType, overrides map[string]bool, businessLineKey string, values map[string]json.RawMessage) ([]string, error) {
	if len(overrides) > 80 {
		return nil, invalidRecordRoleAppearanceOverride()
	}
	for roleID := range overrides {
		policy, configured := kind.RoleAppearancePolicies[roleID]
		if !configured || !slices.Contains(kind.RoleIDs, roleID) || !canOverrideRecordRoleAppearance(policy) {
			return nil, invalidRecordRoleAppearanceOverride()
		}
	}
	var inactive []string
	for _, id := range kind.RoleIDs {
		if active, supplied := overrides[id]; supplied {
			if !active {
				inactive = append(inactive, id)
			}
		} else if !roleAppearsByDefault(kind.RoleAppearancePolicies[id], businessLineKey, values) {
			inactive = append(inactive, id)
		}
	}
	return inactive, nil
}

func roleAppearsByDefault(policy RoleAppearancePolicy, businessLineKey string, values map[string]json.RawMessage) bool {
	switch policy.Mode {
	case roleAppearanceManual:
		return false
	case roleAppearanceConditional:
		return slices.ContainsFunc(policy.Groups, func(group RoleAppearanceGroup) bool {
			return recordCreationRuleMatches(group.Conditions, group.BusinessLineKey, businessLineKey, values)
		})
	default:
		return true
	}
}

func invalidRecordRoleAppearanceOverride() error {
	return invalid("invalid_role_appearance_override", "只能手动调整当前工作项类型允许增删的角色")
}

func canOverrideRecordRoleAppearance(policy RoleAppearancePolicy) bool {
	return policy.Mode == roleAppearanceManual || policy.AllowOverride
}

type RecordRoleAppearanceOption struct {
	RoleID string `json:"roleId"`
	Name   string `json:"name"`
	Active bool   `json:"active"`
}

func loadRecordRoleAppearanceDefinition(ctx context.Context, access recordAccess, record Record) ([]ProjectRoleDefinition, map[string]RoleAppearancePolicy, error) {
	if len(record.RoleDefinitions)+len(record.inactiveRoleIDs) == 0 {
		return nil, nil, nil
	}
	revision, flow, err := recordWorkflowMigrationOrigin(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID)
	if err != nil || flow == nil || len(flow.Roles) == 0 {
		return nil, nil, err
	}
	definition, err := loadProjectDefinition(ctx, access.tx, access.actor.TenantID, access.projectID, revision)
	if err != nil {
		return nil, nil, err
	}
	kind, err := configuredProjectType(definition, record.TypeID)
	if err != nil {
		return nil, nil, err
	}
	return flow.Roles, kind.RoleAppearancePolicies, nil
}

func loadRecordRoleAppearanceOptions(ctx context.Context, access recordAccess, record Record) ([]RecordRoleAppearanceOption, error) {
	roles, policies, err := loadRecordRoleAppearanceDefinition(ctx, access, record)
	if err != nil || len(policies) == 0 {
		return nil, err
	}
	var options []RecordRoleAppearanceOption
	for _, role := range roles {
		if canOverrideRecordRoleAppearance(policies[role.ID]) {
			options = append(options, RecordRoleAppearanceOption{
				RoleID: role.ID, Name: role.Name, Active: !slices.Contains(record.inactiveRoleIDs, role.ID),
			})
		}
	}
	return options, nil
}

func applyRecordRoleAppearance(ctx context.Context, access recordAccess, record *Record, overrides map[string]bool) (activated, deactivated []string, err error) {
	if len(overrides) == 0 {
		return nil, nil, nil
	}
	roles, policies, err := loadRecordRoleAppearanceDefinition(ctx, access, *record)
	if err != nil {
		return nil, nil, err
	}
	roleByID := indexBy(roles, func(role ProjectRoleDefinition) string { return role.ID })
	inactive := make(map[string]bool, len(record.inactiveRoleIDs))
	for _, id := range record.inactiveRoleIDs {
		inactive[id] = true
	}
	for _, id := range slices.Sorted(maps.Keys(overrides)) {
		if roleByID[id].ID == "" || !canOverrideRecordRoleAppearance(policies[id]) {
			return nil, nil, invalidRecordRoleAppearanceOverride()
		}
		switch {
		case overrides[id] && inactive[id]:
			delete(inactive, id)
			activated = append(activated, id)
		case !overrides[id] && !inactive[id]:
			inactive[id] = true
			deactivated = append(deactivated, id)
		}
	}
	if len(activated)+len(deactivated) != 0 {
		record.inactiveRoleIDs = slices.Sorted(maps.Keys(inactive))
		record.RoleDefinitions = activeRecordRoles(roles, record.inactiveRoleIDs)
	}
	if len(deactivated) != 0 && len(record.RoleAssignments) != 0 {
		record.RoleAssignments = maps.Clone(record.RoleAssignments)
		for _, id := range deactivated {
			delete(record.RoleAssignments, id)
		}
	}
	return activated, deactivated, nil
}

func validateInactiveRoleAssignments(assignments map[string][]string, inactive []string) error {
	for _, id := range inactive {
		if len(assignments[id]) > 0 {
			return invalid("inactive_record_role", "请先启用角色，再为其分配人员")
		}
	}
	return nil
}

// activeRecordRoles returns the record's active roles, or nil when it has none, so a record
// read from a stored snapshot and one built in memory compare equal.
func activeRecordRoles(roles []ProjectRoleDefinition, inactive []string) []ProjectRoleDefinition {
	if len(inactive) > 0 {
		roles = slices.DeleteFunc(slices.Clone(roles), func(role ProjectRoleDefinition) bool {
			return slices.Contains(inactive, role.ID)
		})
	}
	if len(roles) == 0 {
		return nil
	}
	return roles
}

func recordInactiveRoleIDsColumn(ids []string) (any, error) {
	if len(ids) == 0 {
		return nil, nil
	}
	encoded, err := json.Marshal(ids)
	return string(encoded), err
}

func readHistoricalRecordBusinessLineRoutingKey(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID string) (string, error) {
	// Historical assignments keep their own routing key while the directory line is disabled.
	var key string
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(line.routing_key, '')
		FROM records r
		JOIN space_business_lines line ON (line.tenant_id, line.space_id, line.id) =
			(r.tenant_id, r.business_line_space_id, r.business_line_id)
		WHERE (r.tenant_id, r.project_id, r.id) = ($1, $2, $3)`, tenantID, projectID, recordID).Scan(&key)
	return key, err
}

func workflowMigrationInactiveRoles(ctx context.Context, access recordAccess, before Record, source *recordFlowSnapshot, target ProjectWorkItemType) ([]string, error) {
	var sourceRoles []ProjectRoleDefinition
	if source != nil {
		sourceRoles = source.Roles
	}
	previousRoles := indexBy(sourceRoles, func(role ProjectRoleDefinition) string { return role.ID })
	needsRoutingKey := before.BusinessLineID != "" && slices.ContainsFunc(target.RoleIDs, func(id string) bool {
		return previousRoles[id].ID == "" &&
			slices.ContainsFunc(target.RoleAppearancePolicies[id].Groups, func(group RoleAppearanceGroup) bool {
				return group.BusinessLineKey != ""
			})
	})
	var key string
	if needsRoutingKey {
		var err error
		key, err = readHistoricalRecordBusinessLineRoutingKey(ctx, access.tx, access.actor.TenantID, access.projectID, before.ID)
		if err != nil {
			return nil, err
		}
	}
	var inactive []string
	for _, id := range target.RoleIDs {
		if previousRoles[id].ID != "" {
			if slices.Contains(before.inactiveRoleIDs, id) {
				inactive = append(inactive, id)
			}
		} else if !roleAppearsByDefault(target.RoleAppearancePolicies[id], key, before.Values) {
			inactive = append(inactive, id)
		}
	}
	return inactive, nil
}
