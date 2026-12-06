package store

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"

	"ones.local/backend/internal/crossspacekit"
)

type RecordFormCrossSpaceField struct {
	ID                string   `json:"id"`
	Name              string   `json:"name"`
	Required          bool     `json:"required"`
	ReadOnly          bool     `json:"readOnly"`
	RelationID        string   `json:"relationId,omitempty"`
	Max               *int     `json:"max,omitempty"`
	WorkflowIDs       []string `json:"workflowIds,omitempty"`
	PathSourceFieldID string   `json:"pathSourceFieldId,omitempty"`
}

type CrossSpaceFieldCandidateQueryInput = crossspacekit.CrossSpaceFieldCandidateQueryInput

func (s *Store) CrossSpaceFieldCandidates(ctx context.Context, actor Principal, projectID, typeID, fieldID string,
	input CrossSpaceFieldCandidateQueryInput) (CrossSpaceCandidatePage, error) {
	if s.crossSpaceConfiguration == nil {
		return CrossSpaceCandidatePage{}, errMissingCrossSpaceConfiguration
	}
	return s.crossSpaceConfiguration.CrossSpaceFieldCandidates(ctx, crossSpaceActor(actor), projectID, typeID, fieldID, input)
}

func validCrossSpaceCandidateText(value string) bool {
	return crossspacekit.ValidCandidateSearch(value)
}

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
		if binding.hasReadRestrictions() || (field.Kind != "text" && field.Kind != "select" && field.Kind != "multi_select") {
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

func populateCrossSpaceRecordForm(ctx context.Context, access recordAccess, result *RecordForm, record Record,
	kind ProjectWorkItemType, create, canEdit bool) error {
	showsField := func(field ProjectCrossSpaceFieldDefinition) bool {
		return (create && slices.Contains(field.Contexts, crossSpaceFieldCreate)) || (!create && field.Applies(crossSpaceFieldDetail, record.WorkflowID))
	}
	if !slices.ContainsFunc(kind.CrossSpaceFields, showsField) {
		return nil
	}
	snapshot, err := loadCrossSpaceFieldBindings(ctx, access.tx, access.actor.TenantID, access.projectID)
	if err != nil {
		return err
	}
	result.CrossSpaceFieldBindingsRevision = &snapshot.Revision
	bindings := crossSpaceFieldRelationIDs(snapshot.Bindings, kind.ID)
	canReadPeer := record.ArchivedAt == nil
	if canReadPeer && access.actor.IsApplication() {
		if err := appInstallationAccess(ctx, access.tx, access.actor, ApplicationScopeWorkItemsRead, false); err != nil {
			var domain *Error
			if !errors.As(err, &domain) || domain.Code != "insufficient_scope" {
				return err
			}
			canReadPeer = false
		}
	}
	var anchor crossSpaceLinkRecord
	if canReadPeer {
		if create {
			anchor, err = newCrossSpaceFieldAnchor(ctx, access, kind.ID, kind.DefaultWorkflowID)
		} else {
			anchor, err = loadCrossSpaceLinkRecord(ctx, access.tx, access.actor.TenantID, access.projectID, record.ID)
		}
		if err != nil {
			return err
		}
	}
	readOptions := make(map[string]map[string]CrossSpaceRelation)
	writeOptions := make(map[string]map[string]CrossSpaceRelation)
	for _, field := range kind.CrossSpaceFields {
		if !showsField(field) {
			continue
		}
		projected := RecordFormCrossSpaceField{ID: field.ID, Name: field.Name, Required: create && field.RequiredOnCreate,
			ReadOnly: true, WorkflowIDs: field.WorkflowIDs}
		if relationID := bindings[field.ID]; canReadPeer && relationID != "" {
			if create {
				anchor.flowKey = kind.DefaultWorkflowID
				if len(field.WorkflowIDs) > 0 {
					anchor.flowKey = field.WorkflowIDs[0]
				}
			}
			if readOptions[anchor.flowKey] == nil {
				options, err := crossSpaceLinkOptionsForAccess(ctx, access.tx, access.actor, anchor, create)
				if err != nil {
					return err
				}
				readOptions[anchor.flowKey] = indexBy(options, func(relation CrossSpaceRelation) string { return relation.ID })
			}
			if relation := readOptions[anchor.flowKey][relationID]; relation.ID != "" {
				projected.RelationID = relation.ID
				if create {
					projected.PathSourceFieldID = crossSpacePathSourceField(kind, snapshot.Bindings, bindings, field.ID)
				}
				projected.Max = relation.TargetMax
				if anchor.matches(relation.Source) {
					projected.Max = relation.SourceMax
				}
				if create && canEdit {
					projected.ReadOnly = false
				} else if canEdit {
					if writeOptions[anchor.flowKey] == nil {
						options, err := crossSpaceLinkOptionsForAccess(ctx, access.tx, access.actor, anchor, true)
						if err != nil {
							return err
						}
						writeOptions[anchor.flowKey] = indexBy(options, func(relation CrossSpaceRelation) string { return relation.ID })
					}
					projected.ReadOnly = writeOptions[anchor.flowKey][relationID].ID == ""
				}
			}
		}
		result.CrossSpaceFields = append(result.CrossSpaceFields, projected)
	}
	return nil
}

func crossSpacePathSourceField(kind ProjectWorkItemType, projectBindings []ProjectCrossSpaceFieldBinding, relationIDs map[string]string, fieldID string) string {
	for _, binding := range projectBindings {
		if binding.TypeID != kind.ID || binding.FieldID != fieldID || binding.CandidateScope == nil || binding.CandidateScope.SharedPath == nil {
			continue
		}
		for _, field := range kind.CrossSpaceFields {
			if field.ID != fieldID && slices.Contains(field.Contexts, crossSpaceFieldCreate) &&
				relationIDs[field.ID] == binding.CandidateScope.SharedPath.SourceRelationID {
				return field.ID
			}
		}
	}
	return ""
}
