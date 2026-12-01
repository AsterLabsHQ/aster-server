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
func projectSpaceAuditDetails(eventType string, raw []byte) (map[string]any, error) {
	details := make(map[string]any)
	if len(raw) == 0 {
		return details, nil
	}
	var recorded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &recorded); err != nil {
		return nil, fmt.Errorf("decode space audit details: %w", err)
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
	case "space.project_template_draft_derived":
		projectSpaceAuditFields(details, recorded, "templateId", "draftRevision")
	case "space.project_template_published":
		projectSpaceAuditFields(details, recorded, "templateId", "templateRevision", "draftRevision")
	case "space.project_template_deleted", "space.project_template_restored":
		projectSpaceAuditFields(details, recorded, "templateId", "lifecycleRevision")
	case "space.project_deleted", "space.project_restored":
		projectSpaceAuditFields(details, recorded, "projectId", "lifecycleRevision")
	case "space.deleted", "space.restored":
		projectSpaceAuditFields(details, recorded, "spaceId", "lifecycleRevision")
	case projectTemplateComponentsImported:
		projectSpaceAuditFields(details, recorded, "templateId", "draftRevision")
	case "space.panorama_view_created", "space.panorama_view_updated", "space.panorama_view_deleted", "space.panorama_view_restored":
		projectSpaceAuditFields(details, recorded, "viewId", "revision")
	case "space.metric_board_created", "space.metric_board_updated", "space.metric_board_access_updated",
		"space.metric_board_deleted", "space.metric_board_restored":
		addSpaceAuditValue(details, "boardId", recorded["boardId"], ValidMetricBoardID)
		addProjectAuditRevisions(details, recorded, "revision")
	case "space.metric_chart_created", "space.metric_chart_updated", "space.metric_chart_deleted", "space.metric_chart_restored":
		projectSpaceAuditFields(details, recorded, "chartId", "ownerKind", "ownerId", "revision")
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
		case "id", "spaceId", "projectId", "memberId", "templateId", "viewId", "ownerId", "relationId":
			addSpaceAuditValue(result, key, raw, configIdentifier.MatchString)
		case "chartId":
			addSpaceAuditValue(result, key, raw, ValidMetricChartID)
		case "ownerKind":
			addSpaceAuditEnum(result, key, raw, metricChartPanoramaViewOwner, metricChartBoardOwner)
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
		case "revision", "draftRevision", "templateRevision":
			addSpaceAuditValue(result, key, raw, func(value int64) bool { return value >= 0 })
		case "lifecycleRevision":
			addSpaceAuditValue(result, key, raw, func(value int64) bool { return value > 0 })
		case "showLateNodes", "active", "enabled", "initiatedHere":
			addSpaceAuditValue[bool](result, key, raw, nil)
		case "memberIds", "departmentIds", "adminDepartmentIds", "memberDepartmentIds":
			addSpaceAuditValue(result, key, raw, func(values []string) bool { return validDefinitionIDs(values, 1000) })
		case "approverMemberIds":
			addSpaceAuditValue(result, key, raw, func(values []string) bool { return validDefinitionIDs(values, 50) })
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
