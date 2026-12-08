package store

import (
	"context"
	"encoding/json"
	"strings"

	"ones.local/backend/internal/crossspacekit"
	"ones.local/backend/internal/workitemkit"
)

type RecordFormCrossSpaceField = workitemkit.RecordFormCrossSpaceField

type CrossSpaceFieldCandidateQueryInput = crossspacekit.CrossSpaceFieldCandidateQueryInput

func normalizeCrossSpaceCandidateDraftValues(values map[string]json.RawMessage) (map[string]json.RawMessage, bool) {
	if len(values) > 200 {
		return nil, false
	}
	normalized := make(map[string]json.RawMessage, len(values))
	for id, value := range values {
		var draft any
		if !configIdentifier.MatchString(id) || !validFieldJSON(value) || json.Unmarshal(value, &draft) != nil {
			return nil, false
		}
		switch draft := draft.(type) {
		case nil:
		case string:
			if strings.ContainsRune(draft, 0) {
				return nil, false
			}
		case []any:
			for _, item := range draft {
				name, ok := item.(string)
				if !ok || strings.ContainsRune(name, 0) {
					return nil, false
				}
			}
		default:
			return nil, false
		}
		canonical, err := json.Marshal(draft)
		if err != nil {
			return nil, false
		}
		normalized[id] = canonical
	}
	return normalized, true
}

func crossSpaceCandidateDraftValues(ctx context.Context, access recordAccess, config ProjectDefinition, kind ProjectWorkItemType,
	submitted map[string]json.RawMessage) ([]byte, error) {
	fields := projectTypeFields(config, kind)
	// Required fields that occur later in the creation form must not block candidate lookup.
	bindings := kind.FieldBindings
	kind.FieldBindings = nil
	preview := make(map[string]json.RawMessage)
	for _, binding := range bindings {
		field := fields[binding.FieldID]
		if binding.HasReadRestrictions() || (field.Kind != "text" && field.Kind != "select" && field.Kind != "multi_select") {
			continue
		}
		binding.Required = false
		kind.FieldBindings = append(kind.FieldBindings, binding)
		if value, ok := submitted[binding.FieldID]; ok {
			allowed, err := access.allowsField(ctx, Record{TypeID: kind.ID},
				recordFieldGrant{roles: binding.WriteRoleIDs, groups: binding.WriteGroupIDs}, false)
			if err != nil {
				return nil, err
			}
			if allowed {
				preview[binding.FieldID] = value
			}
		}
	}
	resolved, err := recordDefaults(preview, config, kind)
	if err != nil {
		return nil, err
	}
	return json.Marshal(resolved)
}

func newCrossSpaceFieldAnchor(ctx context.Context, access recordAccess, typeID, workflowID string) (crossSpaceLinkRecord, error) {
	var anchor crossSpaceLinkRecord
	if err := access.tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE tenant_id = $1 AND id = $2`,
		access.actor.TenantID, access.projectID).Scan(&anchor.SpaceID); err != nil {
		return anchor, err
	}
	anchor.ProjectID, anchor.TypeID, anchor.flowKey = access.projectID, typeID, workflowID
	return anchor, nil
}
