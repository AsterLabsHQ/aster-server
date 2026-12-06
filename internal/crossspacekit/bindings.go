package crossspacekit

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
)

type ProjectCrossSpaceFieldBinding struct {
	TypeID         string                    `json:"typeId"`
	FieldID        string                    `json:"fieldId"`
	RelationID     string                    `json:"relationId"`
	CandidateScope *CrossSpaceCandidateScope `json:"candidateScope,omitempty"`
}

type ProjectCrossSpaceField struct {
	TypeID   string `json:"typeId"`
	FieldID  string `json:"fieldId"`
	TypeName string `json:"typeName"`
	Name     string `json:"name"`
}

type ProjectCrossSpaceFieldBindingOption struct {
	ProjectCrossSpaceFieldBinding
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

// BindingCollaborators provide same-transaction access to project and work item facts.
type BindingCollaborators struct {
	LockTenantDirectory     func(context.Context, *sql.Tx, string) error
	RequireConfigAdmin      func(context.Context, *sql.Tx, Actor, string, bool) (int64, error)
	LoadFieldBindingTypes   func(context.Context, *sql.Tx, string, string, int64) ([]FieldBindingType, error)
	ReadPublicCandidateType func(context.Context, *sql.Tx, Actor, CrossSpaceRelationEndpoint) (FieldBindingType, error)
	ReadCandidateSpaceName  func(context.Context, *sql.Tx, Actor, string) (string, error)
	ValidateBusinessLines   func(context.Context, *sql.Tx, string, string, []ProjectCrossSpaceFieldBinding) error
	AppendBindingEvent      func(context.Context, *sql.Tx, Actor, string, int64) error
	NormalizeDraftValues    func(map[string]json.RawMessage) (map[string]json.RawMessage, bool)
	PrepareDraftForm        func(context.Context, *sql.Tx, Actor, string, string) (DraftCandidateForm, error)
	ListDraftRelations      func(context.Context, *sql.Tx, Actor, DraftCandidateSource) ([]CrossSpaceRelation, error)
	QueryDraftCandidates    func(context.Context, *sql.Tx, Actor, DraftCandidateQuery) (CrossSpaceCandidatePage, error)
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
		ProjectCrossSpaceFieldBinding: ProjectCrossSpaceFieldBinding{TypeID: typeID, FieldID: field.ID, RelationID: relation.ID},
		Name:                          name, Max: limit,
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

type DraftCandidateQuery struct {
	Source     DraftCandidateSource
	RelationID string
	Target     CrossSpaceRelationEndpoint
	Search     string
	Position   CursorPosition
	Limit      int
	Scope      string
}
