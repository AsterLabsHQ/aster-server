package store

import (
	"encoding/json"
	"fmt"
	"slices"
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
		addProjectAuditRevisions(details, recorded, "spaceReleaseRevision", "templateRevision")
		addSpaceAuditValue(details, "permissionGroupMappingCount", recorded["permissionGroupMappingCount"], nonnegativeProjectAuditNumber)
		addSpaceAuditValue[bool](details, "includeSampleData", recorded["includeSampleData"], nil)
	case "project.deleted", "project.restored":
		addProjectAuditRevisions(details, recorded, "lifecycleRevision")
	case "project.config_published":
		addProjectAuditRevisions(details, recorded, "revision", "definitionProjectRevision", "restoredFromRevision")
	case "project.space_release_adopted":
		addProjectAuditRevisions(details, recorded, "projectRevision", "spaceReleaseRevision", "previousSpaceReleaseRevision")
	case projectDefinitionDraftRestoredEvent:
		addProjectAuditRevisions(details, recorded, "sourceDefinitionRevision", "draftRevision", "baseProjectRevision")
	case "project.template_created":
		// An older project can be captured before its first config publication.
		addSpaceAuditValue(details, "configRevision", recorded["configRevision"], nonnegativeProjectAuditNumber)
		addProjectAuditRevisions(details, recorded, "spaceReleaseRevision")
		addSpaceAuditValue[bool](details, "independentDefinitions", recorded["independentDefinitions"], nil)
	case "project.template_published":
		addProjectAuditRevisions(details, recorded, "templateRevision", "draftRevision", "spaceReleaseRevision")
		addSpaceAuditValue[bool](details, "independentDefinitions", recorded["independentDefinitions"], nil)
	case "project.template_upgraded":
		addProjectAuditRevisions(details, recorded, "projectRevision", "templateRevision")
		addSpaceAuditValue(details, "sections", recorded["sections"], validProjectAuditUpgradeSections)
	case "project.member_added":
		addSpaceAuditEnum(details, "role", recorded["role"], "admin", "editor", "viewer")
	case "project.member_role_changed":
		addSpaceAuditEnum(details, "previousRole", recorded["previousRole"], "admin", "editor", "viewer")
		addSpaceAuditEnum(details, "role", recorded["role"], "admin", "editor", "viewer")
	case "project.member_removed":
		addSpaceAuditEnum(details, "previousRole", recorded["previousRole"], "admin", "editor", "viewer")
	case "project.role_default_bindings_updated", "project.cross_space_field_bindings_updated":
		addProjectAuditRevisions(details, recorded, "revision")
	case "project.cross_project_date_rule_bindings_updated":
		addProjectAuditRevisions(details, recorded, "revision")
		addSpaceAuditValue(details, "bindingCount", recorded["bindingCount"], nonnegativeProjectAuditNumber)
	case "automation.template_activated":
		addProjectAuditRevisions(details, recorded, "projectConfigRevision")
	case "automation.rule_created", "automation.rule_updated", "automation.rule_paused":
		addProjectAuditRevisions(details, recorded, "revision", "previousRevision", "projectConfigRevision")
		addSpaceAuditValue[bool](details, "enabled", recorded["enabled"], nil)
	}
	// Shared view events are represented by their audited resource.
	return details, nil
}

func addProjectAuditRevisions(details map[string]any, recorded map[string]json.RawMessage, keys ...string) {
	for _, key := range keys {
		addSpaceAuditValue(details, key, recorded[key], func(value int64) bool { return value > 0 })
	}
}

func nonnegativeProjectAuditNumber(value int64) bool {
	return value >= 0
}

func validProjectAuditUpgradeSections(sections []string) bool {
	if len(sections) < 1 || len(sections) > len(projectTemplateUpgradeSections) {
		return false
	}
	for index, section := range sections {
		if !slices.Contains(projectTemplateUpgradeSections, section) || slices.Contains(sections[:index], section) {
			return false
		}
	}
	return true
}
