package definition

import (
	"encoding/json"
	"fmt"

	"ones.local/backend/internal/definitionkit"
	platformid "ones.local/backend/internal/platform/id"
)

const (
	projectDefinitionDraftRestoredEvent = "project.definition_draft_restored"
	metricChartProjectViewOwner         = "project_view"
	metricChartBoardOwner               = "metric_board"
)

// A project configuration event may be caused by a resource outside the
// project. Keep only the local effect and a small set of version metadata.
// The audit resource and actor have their own scope checks.
func projectProjectConfigurationAuditDetails(eventType string, raw []byte) (map[string]any, error) {
	details := make(map[string]any)
	if len(raw) == 0 {
		return details, nil
	}
	var recorded map[string]json.RawMessage
	if err := json.Unmarshal(raw, &recorded); err != nil {
		return nil, fmt.Errorf("decode project configuration audit details: %w", err)
	}
	switch eventType {
	case "project.created":
		addProjectAuditRevisions(details, recorded, "templateRevision")
		definitionkit.AddSpaceAuditValue(details, "permissionGroupMappingCount", recorded["permissionGroupMappingCount"], nonnegativeProjectAuditNumber)
		definitionkit.AddSpaceAuditValue[bool](details, "includeSampleData", recorded["includeSampleData"], nil)
	case "project.deleted", "project.restored":
		addProjectAuditRevisions(details, recorded, "lifecycleRevision")
	case "project.config_published":
		addProjectAuditRevisions(details, recorded, "revision", "restoredFromRevision")
	case projectDefinitionDraftRestoredEvent:
		addProjectAuditRevisions(details, recorded, "sourceDefinitionRevision", "draftRevision", "baseProjectRevision")
	case "project.template_created":
		addProjectAuditRevisions(details, recorded, "configRevision")
	case "project.type_reuse_created", "project.type_reuse_approved", "project.type_reuse_synced",
		"project.type_reuse_blocked", "project.type_reuse_detached":
		addProjectAuditRevisions(details, recorded, "sourceRevision")
		definitionkit.AddSpaceAuditEnum(details, "state", recorded["state"], "pending", "active", "blocked", "detached")
		definitionkit.AddSpaceAuditValue(details, "targetTypeId", recorded["targetTypeId"], configIdentifier.MatchString)
		definitionkit.AddSpaceAuditValue(details, "issueCode", recorded["issueCode"], configIdentifier.MatchString)
	case "project.cross_space_relation_proposed", "project.cross_space_relation_accepted", "project.cross_space_relation_revoked":
		definitionkit.ProjectSpaceAuditFields(details, recorded, "relationId", "state", "revision", "initiatedHere")
	case "project.cross_space_sync_grant_updated", "project.cross_space_sync_rule_updated",
		"project.cross_space_flow_grant_updated", "project.cross_space_flow_rules_updated",
		"project.cross_space_node_sync_grant_updated", "project.cross_space_node_sync_rules_updated":
		definitionkit.ProjectSpaceAuditFields(details, recorded, "relationId", "direction", "revision", "enabled", "initiatedHere")
	case "project.member_added":
		definitionkit.AddSpaceAuditEnum(details, "role", recorded["role"], "admin", "editor", "viewer")
	case "project.member_role_changed":
		definitionkit.AddSpaceAuditEnum(details, "previousRole", recorded["previousRole"], "admin", "editor", "viewer")
		definitionkit.AddSpaceAuditEnum(details, "role", recorded["role"], "admin", "editor", "viewer")
	case "project.member_removed":
		definitionkit.AddSpaceAuditEnum(details, "previousRole", recorded["previousRole"], "admin", "editor", "viewer")
	case "project.role_default_bindings_updated", "project.cross_space_field_bindings_updated":
		addProjectAuditRevisions(details, recorded, "revision")
	case "project.cross_project_date_rule_bindings_updated":
		addProjectAuditRevisions(details, recorded, "revision")
		definitionkit.AddSpaceAuditValue(details, "bindingCount", recorded["bindingCount"], nonnegativeProjectAuditNumber)
	case "project.metric_chart_created", "project.metric_chart_updated", "project.metric_chart_deleted", "project.metric_chart_restored":
		definitionkit.AddSpaceAuditValue(details, "chartId", recorded["chartId"], platformid.IsValidUUIDv7)
		definitionkit.AddSpaceAuditEnum(details, "ownerKind", recorded["ownerKind"], metricChartProjectViewOwner, metricChartBoardOwner)
		definitionkit.AddSpaceAuditValue(details, "ownerId", recorded["ownerId"], configIdentifier.MatchString)
		addProjectAuditRevisions(details, recorded, "revision")
	case "project.metric_board_created", "project.metric_board_updated", "project.metric_board_access_updated",
		"project.metric_board_deleted", "project.metric_board_restored":
		definitionkit.AddSpaceAuditValue(details, "boardId", recorded["boardId"], platformid.IsValidUUIDv7)
		addProjectAuditRevisions(details, recorded, "revision")
	case "automation.template_activated":
		addProjectAuditRevisions(details, recorded, "projectConfigRevision")
	case "automation.rule_created", "automation.rule_updated", "automation.rule_paused", "automation.rule_deleted":
		addProjectAuditRevisions(details, recorded, "revision", "previousRevision", "projectConfigRevision")
		definitionkit.AddSpaceAuditValue[bool](details, "enabled", recorded["enabled"], nil)
	}
	// Shared view events are represented by their audited resource.
	return details, nil
}

func addProjectAuditRevisions(details map[string]any, recorded map[string]json.RawMessage, keys ...string) {
	for _, key := range keys {
		definitionkit.AddSpaceAuditValue(details, key, recorded[key], func(value int64) bool { return value > 0 })
	}
}

func nonnegativeProjectAuditNumber(value int64) bool {
	return value >= 0
}
