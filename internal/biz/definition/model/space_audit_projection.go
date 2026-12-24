package model

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
)

// Space audit rows can be mirrored or derived from another space. Project
// only selected local identifiers and metadata. Full snapshots, source
// definitions, and actor data stay outside this projection.
func ProjectSpaceAuditDetails(eventType string, raw []byte) (map[string]any, error) {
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
		ProjectSpaceAuditFields(details, recorded, "changedFields")
		projectSpaceAuditBeforeAfter(details, recorded, "spaceId", "name", "iconKey", "baseTimeZone", "showLateNodes", "revision")
	case "space.user_group_created", "space.user_group_updated":
		projectSpaceAuditBeforeAfter(details, recorded, "id", "spaceId", "name", "active", "revision", "memberIds", "departmentIds")
	case "space.system_department_grants_updated":
		ProjectSpaceAuditFields(details, recorded, "revision")
		projectSpaceAuditBeforeAfter(details, recorded, "revision", "adminDepartmentIds", "memberDepartmentIds")
	case "space.membership_updated":
		ProjectSpaceAuditFields(details, recorded, "memberId", "action", "previousRole", "role")
	case "space.access_policy_updated":
		ProjectSpaceAuditFields(details, recorded, "revision")
		projectSpaceAuditBeforeAfter(details, recorded, "revision", "approverMemberIds")
	case "space.access_request_submitted":
		AddSpaceAuditEnum(details, "status", recorded["status"], "pending")
	case "space.access_request_superseded":
		AddSpaceAuditEnum(details, "status", recorded["status"], "superseded")
	case "space.access_request_decided":
		AddSpaceAuditEnum(details, "status", recorded["status"], "approved", "rejected")
	case "space.project_template_draft_derived":
		ProjectSpaceAuditFields(details, recorded, "templateId", "draftRevision")
	case "space.project_template_published":
		ProjectSpaceAuditFields(details, recorded, "templateId", "templateRevision", "draftRevision")
	case "space.project_template_deleted", "space.project_template_restored":
		ProjectSpaceAuditFields(details, recorded, "templateId", "lifecycleRevision")
	case "space.project_deleted", "space.project_restored":
		ProjectSpaceAuditFields(details, recorded, "projectId", "lifecycleRevision")
	case "space.deleted", "space.restored":
		ProjectSpaceAuditFields(details, recorded, "spaceId", "lifecycleRevision")
	case "space.project_template_components_imported":
		ProjectSpaceAuditFields(details, recorded, "templateId", "draftRevision")
	case "space.panorama_view_created", "space.panorama_view_updated", "space.panorama_view_deleted", "space.panorama_view_restored":
		ProjectSpaceAuditFields(details, recorded, "viewId", "revision")
	case "space.metric_board_created", "space.metric_board_updated", "space.metric_board_access_updated",
		"space.metric_board_deleted", "space.metric_board_restored":
		AddSpaceAuditValue(details, "boardId", recorded["boardId"], platformid.IsValidUUIDv7)
		AddSpaceAuditValue(details, "revision", recorded["revision"], func(value int64) bool { return value > 0 })
	case "space.metric_chart_created", "space.metric_chart_updated", "space.metric_chart_deleted", "space.metric_chart_restored":
		ProjectSpaceAuditFields(details, recorded, "chartId", "ownerKind", "ownerId", "revision")
	case "space.notification_channel_created", "space.notification_channel_updated", "space.notification_channel_deleted":
		ProjectSpaceAuditFields(details, recorded, "enabled")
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
		ProjectSpaceAuditFields(projected, snapshot, keys...)
		if len(projected) > 0 {
			result[side] = projected
		}
	}
}

func ProjectSpaceAuditFields(result map[string]any, input map[string]json.RawMessage, keys ...string) {
	for _, key := range keys {
		raw := input[key]
		switch key {
		case "id", "spaceId", "projectId", "memberId", "templateId", "viewId", "ownerId", "relationId":
			AddSpaceAuditValue(result, key, raw, spaceIdentifier.MatchString)
		case "chartId":
			AddSpaceAuditValue(result, key, raw, platformid.IsValidUUIDv7)
		case "ownerKind":
			AddSpaceAuditEnum(result, key, raw, "panorama_view", "metric_board")
		case "name":
			AddSpaceAuditValue(result, key, raw, func(value string) bool {
				return utf8.ValidString(value) && strings.TrimSpace(value) != "" && !strings.ContainsRune(value, 0) && utf8.RuneCountInString(value) <= 120
			})
		case "iconKey":
			AddSpaceAuditEnum(result, key, raw, "", "building", "code", "film", "layers", "rocket", "shapes")
		case "baseTimeZone":
			AddSpaceAuditValue(result, key, raw, validSpaceAuditTimeZone)
		case "action":
			AddSpaceAuditEnum(result, key, raw, "added", "removed", "role_changed")
		case "role", "previousRole":
			AddSpaceAuditEnum(result, key, raw, "admin", "member") // no value: the member had or has no role
		case "state":
			AddSpaceAuditEnum(result, key, raw, "pending", "active", "revoked")
		case "direction":
			AddSpaceAuditEnum(result, key, raw, "source_to_target", "target_to_source")
		case "revision", "draftRevision", "templateRevision":
			AddSpaceAuditValue(result, key, raw, func(value int64) bool { return value >= 0 })
		case "lifecycleRevision":
			AddSpaceAuditValue(result, key, raw, func(value int64) bool { return value > 0 })
		case "showLateNodes", "active", "enabled", "initiatedHere":
			AddSpaceAuditValue[bool](result, key, raw, nil)
		case "memberIds", "departmentIds", "adminDepartmentIds", "memberDepartmentIds":
			AddSpaceAuditValue(result, key, raw, func(values []string) bool { return validSpaceAuditIdentifiers(values, 1000) })
		case "approverMemberIds":
			AddSpaceAuditValue(result, key, raw, func(values []string) bool { return validSpaceAuditIdentifiers(values, 50) })
		case "changedFields":
			AddSpaceAuditValue(result, key, raw, validSpaceAuditChangedFields)
		}
	}
}

func AddSpaceAuditEnum(result map[string]any, key string, raw json.RawMessage, choices ...string) {
	AddSpaceAuditValue(result, key, raw, func(value string) bool { return slices.Contains(choices, value) })
}

func AddSpaceAuditValue[T any](result map[string]any, key string, raw json.RawMessage, valid func(T) bool) {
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

func validSpaceAuditTimeZone(name string) bool {
	if name == "" || name == "Local" || name == "posixrules" || len(name) > 128 ||
		strings.HasPrefix(name, "posix/") || strings.HasPrefix(name, "right/") {
		return false
	}
	_, err := time.LoadLocation(name)
	return err == nil
}

func validSpaceAuditIdentifiers(ids []string, limit int) bool {
	if len(ids) > limit {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !spaceIdentifier.MatchString(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}
