package model

import (
	"context"
	"encoding/json"
	"slices"
)

type ProjectCrossSpaceFieldBinding struct {
	TypeID         string                    `json:"typeId"`
	FieldID        string                    `json:"fieldId"`
	RelationID     string                    `json:"relationId"`
	CandidateScope *CrossSpaceCandidateScope `json:"candidateScope"`
}

type ProjectCrossSpaceField struct {
	TypeID   string `json:"typeId"`
	FieldID  string `json:"fieldId"`
	TypeName string `json:"typeName"`
	Name     string `json:"name"`
}

type ProjectCrossSpaceFieldBindingOption struct {
	TypeID                string                                `json:"typeId"`
	FieldID               string                                `json:"fieldId"`
	RelationID            string                                `json:"relationId"`
	Name                  string                                `json:"name"`
	Max                   *int                                  `json:"max,omitempty"`
	CandidateFields       []CrossSpaceCandidateField            `json:"candidateFields,omitempty"`
	SourceCandidateFields []CrossSpaceCandidateField            `json:"sourceCandidateFields,omitempty"`
	SharedPathOptions     []CrossSpaceCandidateSharedPathOption `json:"sharedPathOptions,omitempty"`
}

type ProjectCrossSpaceFieldBindings struct {
	Revision       int64                                 `json:"revision"`
	ConfigRevision int64                                 `json:"configRevision"`
	Fields         []ProjectCrossSpaceField              `json:"fields"`
	Bindings       []ProjectCrossSpaceFieldBinding       `json:"bindings"`
	Options        []ProjectCrossSpaceFieldBindingOption `json:"options"`
}

type ReplaceProjectCrossSpaceFieldBindingsInput struct {
	ExpectedRevision       int64                           `json:"expectedRevision"`
	ExpectedConfigRevision *int64                          `json:"expectedConfigRevision,omitempty"`
	Bindings               []ProjectCrossSpaceFieldBinding `json:"bindings"`
}

// FieldBindingType is the definition snapshot needed to offer cross-space binding options.
type FieldBindingType struct {
	ID                    string
	Name                  string
	Disabled              bool
	WorkflowIDs           []string
	Fields                []ProjectCrossSpaceFieldDefinition
	PublicCandidateFields []CrossSpaceCandidateField
}

type DraftCandidateForm struct {
	Revision          int64
	DefaultWorkflowID string
	WorkflowIDs       []string
	Fields            []ProjectCrossSpaceFieldDefinition
	PrepareSource     func(context.Context, string, string, string, map[string]json.RawMessage) (DraftCandidateSource, error)
	LoadPathLinks     func(context.Context, DraftCandidateSource, map[string]string, string, map[string][]CrossSpaceFieldValue) ([]byte, error)
}

type DraftCandidateSource struct {
	SpaceID        string
	ProjectID      string
	TypeID         string
	WorkflowID     string
	Status         string
	Title          string
	BusinessLineID string
	DraftValues    []byte
	DraftPathLinks []byte
}

func FieldBindingOption(projectID, typeID string, workflows []string, field ProjectCrossSpaceFieldDefinition, relation CrossSpaceRelation) (ProjectCrossSpaceFieldBindingOption, bool) {
	endpoint, name, limit := relation.Source, relation.Name, relation.SourceMax
	if relation.Target.ProjectID == projectID {
		endpoint, name, limit = relation.Target, relation.ReverseName, relation.TargetMax
	}
	if endpoint.ProjectID != projectID || endpoint.TypeID != typeID || !crossSpaceFieldCoveredByEndpoint(workflows, field, endpoint) {
		return ProjectCrossSpaceFieldBindingOption{}, false
	}
	return ProjectCrossSpaceFieldBindingOption{
		TypeID: typeID, FieldID: field.ID, RelationID: relation.ID,
		Name: name, Max: limit,
	}, true
}

func crossSpaceFieldCoveredByEndpoint(workflows []string, field ProjectCrossSpaceFieldDefinition, endpoint CrossSpaceRelationEndpoint) bool {
	if len(endpoint.WorkflowIDs) == 0 {
		return true
	}
	eligible := field.WorkflowIDs
	if len(eligible) == 0 {
		eligible = workflows
	}
	return len(eligible) > 0 && !slices.ContainsFunc(eligible, func(id string) bool {
		return !slices.Contains(endpoint.WorkflowIDs, id)
	})
}
