package store

import (
	"encoding/json"
	"fmt"
	"slices"
	"unicode/utf8"
)

// Space audit rows can be mirrored or derived from another space. Project
// only selected local identifiers and metadata. Full snapshots, source
// definitions, and actor data stay outside this projection.
func projectSpaceConfigurationAuditDetails(eventType string, raw []byte) (map[string]any, error) {
	details := make(map[string]any)
	if len(raw) == 0 {
		return details, nil
	}
	var recorded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &recorded); err != nil {
		return nil, fmt.Errorf("decode space configuration audit details: %w", err)
	}
	switch eventType {
	case "space.settings_updated":
		projectSpaceAuditFields(details, recorded, "changedFields")
		projectSpaceAuditBeforeAfter(details, recorded, "spaceId", "name", "iconKey", "baseTimeZone", "showLateNodes", "revision")
	case "space.user_group_created", "space.user_group_updated":
		projectSpaceAuditBeforeAfter(details, recorded, "id", "spaceId", "name", "active", "revision", "memberIds", "departmentIds")
	case spaceSystemDepartmentGrantsUpdatedEvent:
		projectSpaceAuditFields(details, recorded, "revision")
		projectSpaceAuditBeforeAfter(details, recorded, "revision", "adminDepartmentIds", "memberDepartmentIds")
	case "space.membership_updated":
		projectSpaceAuditFields(details, recorded, "memberId", "action", "previousRole", "role")
	case "space.access_policy_updated":
		projectSpaceAuditFields(details, recorded, "revision")
		projectSpaceAuditBeforeAfter(details, recorded, "revision", "approverMemberIds")
	case "space.access_request_submitted":
		addSpaceAuditEnum(details, "status", recorded["status"], "pending")
	case "space.access_request_superseded":
		addSpaceAuditEnum(details, "status", recorded["status"], "superseded")
	case "space.access_request_decided":
		addSpaceAuditEnum(details, "status", recorded["status"], "approved", "rejected")
	case "space.config_published":
		projectSpaceAuditFields(details, recorded, "revision", "draftRevision")
	case "space.config_copied", "space.config_template_imported":
		projectSpaceAuditFields(details, recorded, "draftRevision")
	case "space.project_template_draft_derived":
		projectSpaceAuditFields(details, recorded, "templateId", "draftRevision", "spaceReleaseRevision", "independentDefinitions")
	case "space.project_template_published":
		projectSpaceAuditFields(details, recorded, "templateId", "templateRevision", "draftRevision", "spaceReleaseRevision", "independentDefinitions")
	case "space.project_template_deleted", "space.project_template_restored":
		projectSpaceAuditFields(details, recorded, "templateId", "lifecycleRevision")
	case "space.project_deleted", "space.project_restored":
		projectSpaceAuditFields(details, recorded, "projectId", "lifecycleRevision")
	case "space.deleted", "space.restored":
		projectSpaceAuditFields(details, recorded, "spaceId", "lifecycleRevision")
	case "space.project_template_copied":
		projectSpaceAuditFields(details, recorded, "templateId", "templateRevision", "spaceReleaseRevision", "independentDefinitions")
	case projectTemplateComponentsImported:
		projectSpaceAuditFields(details, recorded, "templateId", "draftRevision")
	case "space.panorama_view_created", "space.panorama_view_updated", "space.panorama_view_deleted", "space.panorama_view_restored":
		projectSpaceAuditFields(details, recorded, "viewId", "revision")
	case "space.panorama_metric_chart_created", "space.panorama_metric_chart_updated", "space.panorama_metric_chart_deleted", "space.panorama_metric_chart_restored":
		projectSpaceAuditFields(details, recorded, "chartId", "viewId", "revision")
	case "space.cross_space_relation_proposed", "space.cross_space_relation_accepted", "space.cross_space_relation_revoked":
		projectSpaceAuditFields(details, recorded, "relationId", "state", "revision", "initiatedHere")
	case "space.cross_space_sync_grant_updated", "space.cross_space_sync_rule_updated",
		"space.cross_space_flow_grant_updated", "space.cross_space_flow_rules_updated",
		"space.cross_space_node_sync_grant_updated", "space.cross_space_node_sync_rules_updated":
		projectSpaceAuditFields(details, recorded, "relationId", "direction", "revision", "enabled", "initiatedHere")
	case "space.template_sync_linked", "space.template_sync_blocked":
		projectSpaceAuditFields(details, recorded, "draftRevision")
	case "space.template_sync_applied":
		projectSpaceAuditFields(details, recorded, "draftRevision", "targetSpaceReleaseRevision")
	}
	return details, nil
}

func projectSpaceAuditBeforeAfter(result map[string]any, input map[string]json.RawMessage, keys ...string) {
	for _, side := range []string{"before", "after"} {
		var snapshot map[string]json.RawMessage
		if value := input[side]; len(value) == 0 || json.Unmarshal(value, &snapshot) != nil {
			continue
		}
		projected := make(map[string]any)
		projectSpaceAuditFields(projected, snapshot, keys...)
		if len(projected) > 0 {
			result[side] = projected
		}
	}
}

func projectSpaceAuditFields(result map[string]any, input map[string]json.RawMessage, keys ...string) {
	for _, key := range keys {
		raw := input[key]
		switch key {
		case "id", "spaceId", "projectId", "memberId", "templateId", "viewId", "chartId", "relationId":
			addSpaceAuditValue(result, key, raw, configIdentifier.MatchString)
		case "name":
			addSpaceAuditValue(result, key, raw, func(value string) bool {
				return utf8.ValidString(value) && configText(value, 120)
			})
		case "iconKey":
			addSpaceAuditEnum(result, key, raw, "", "building", "code", "film", "layers", "rocket", "shapes")
		case "baseTimeZone":
			addSpaceAuditValue(result, key, raw, validAutomationTimeZone)
		case "action":
			addSpaceAuditEnum(result, key, raw, "added", "removed", "role_changed")
		case "role", "previousRole":
			addSpaceAuditEnum(result, key, raw, "", "admin", "member")
		case "state":
			addSpaceAuditEnum(result, key, raw, crossSpaceRelationPending, crossSpaceRelationActive, crossSpaceRelationRevoked)
		case "direction":
			addSpaceAuditEnum(result, key, raw, CrossSpaceSyncSourceToTarget, CrossSpaceSyncTargetToSource)
		case "revision", "draftRevision", "templateRevision", "spaceReleaseRevision", "targetSpaceReleaseRevision":
			addSpaceAuditValue(result, key, raw, func(value int64) bool { return value >= 0 })
		case "lifecycleRevision":
			addSpaceAuditValue(result, key, raw, func(value int64) bool { return value > 0 })
		case "showLateNodes", "active", "enabled", "initiatedHere", "independentDefinitions":
			addSpaceAuditValue[bool](result, key, raw, nil)
		case "memberIds", "departmentIds", "adminDepartmentIds", "memberDepartmentIds":
			addSpaceAuditValue(result, key, raw, func(values []string) bool { return validSpaceIDs(values, 1000) })
		case "approverMemberIds":
			addSpaceAuditValue(result, key, raw, func(values []string) bool { return validSpaceIDs(values, 50) })
		case "changedFields":
			addSpaceAuditValue(result, key, raw, validSpaceAuditChangedFields)
		}
	}
}

func addSpaceAuditEnum(result map[string]any, key string, raw json.RawMessage, choices ...string) {
	addSpaceAuditValue(result, key, raw, func(value string) bool { return slices.Contains(choices, value) })
}

func addSpaceAuditValue[T any](result map[string]any, key string, raw json.RawMessage, valid func(T) bool) {
	var value *T
	if len(raw) > 0 && json.Unmarshal(raw, &value) == nil && value != nil && (valid == nil || valid(*value)) {
		result[key] = *value
	}
}

func validSpaceAuditChangedFields(fields []string) bool {
	if len(fields) > 4 {
		return false
	}
	for _, field := range fields {
		switch field {
		case "name", "iconKey", "baseTimeZone", "showLateNodes":
		default:
			return false
		}
	}
	return true
}
