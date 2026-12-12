// Package importexportkit defines the transaction-bound collaborators of the import domain.
package importexportkit

import (
	"context"
	"database/sql"
	"encoding/json"

	"ones.local/backend/internal/authz"
)

// Actor distinguishes an authenticated installation request from a queued
// installation execution. Queue workers carry no bearer and use a live proof
// bound to their current transaction.
type Actor struct {
	authz.Subject
	Bearer    authz.InstallationBearer
	RequestID string
}

func (actor Actor) IsApplication() bool {
	return actor.Kind() == authz.Installation
}

type Option struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

type Field struct {
	ID            string
	Name          string
	Kind          string
	Required      bool
	Options       []Option
	ReadRoleIDs   []string
	WriteRoleIDs  []string
	ReadGroupIDs  []string
	WriteGroupIDs []string
	ValidateValue func(json.RawMessage) error
}

type Relation struct {
	ID             string
	Name           string
	ReverseName    string
	SourceTypeID   string
	TargetTypeID   string
	TargetFieldID  string
	TargetOptionID string
	SourceMax      *int
	TargetMax      *int
	Hierarchy      bool
}

type FieldBinding struct {
	FieldID      string
	Required     bool
	DefaultValue json.RawMessage
}

type FormField struct {
	FieldID  string
	Required bool
}

type CrossSpaceField struct {
	ID               string
	Name             string
	Contexts         []string
	RequiredOnCreate bool
}

type WorkItemType struct {
	ID                 string
	IsTask             bool
	Visibility         string
	ReadGroupIDs       []string
	HasVisibilityRules bool
	Fields             map[string]Field
	FieldBindings      []FieldBinding
	FormFields         []FormField
	CrossSpaceFields   []CrossSpaceField
}

type Definition struct {
	Types     []WorkItemType
	Relations []Relation
}

type Schedule struct {
	StartDate       string
	DueDate         string
	EstimateMinutes *int
}

type CreateRecordInitialLink struct {
	RelationID string
	Direction  string
	RecordID   string
}

type CrossSpaceFieldValue struct {
	ProjectID string
	RecordID  string
}

type ImportVersion struct {
	RowNumber int    `json:"rowNumber"`
	Kind      string `json:"kind"`
	RecordID  string `json:"recordId"`
	VersionID string `json:"versionId"`
}

type CreateRecordInput struct {
	MediaUploadID         string
	VersionDescription    string
	TypeID                string
	Title                 string
	Values                map[string]json.RawMessage
	OwnerID               string
	AssigneeIDs           []string
	Schedule              *Schedule
	InitialLinks          []CreateRecordInitialLink
	CrossSpaceFieldValues map[string][]CrossSpaceFieldValue
}

type Member struct {
	ID    string
	Login string
}

type Record struct {
	ID     string
	TypeID string
	Values map[string]json.RawMessage
}

type CrossSpacePeer struct {
	RelationID string
	ProjectID  string
}

type CrossSpaceRelationEndpoint struct {
	SpaceID     string
	ProjectID   string
	TypeID      string
	WorkflowIDs []string
}

type CrossSpaceRelation struct {
	Active bool
	Source CrossSpaceRelationEndpoint
	Target CrossSpaceRelationEndpoint
}

type CrossSpaceEndpoint struct {
	SpaceID   string
	ProjectID string
	TypeID    string
	FlowKey   string
	Disabled  bool
}

// ProjectAccess holds reads and creation checks scoped to one project and
// bound by the composition root to the supplied transaction and actor.
type ProjectAccess struct {
	CheckMediaCreation        func(context.Context, string) error
	VisibleImportVersions     func(context.Context, string) ([]ImportVersion, error)
	Admin                     bool
	CheckCreatable            func(context.Context, string) error
	Definition                func(context.Context, int64, string) (Definition, error)
	AllowsField               func(context.Context, string, Field, bool) (bool, error)
	CanReadPeerType           func(context.Context, WorkItemType) (bool, error)
	CanReadFilterField        func(context.Context, Relation) (bool, error)
	CrossSpacePeers           func(context.Context, string) (map[string]CrossSpacePeer, error)
	VisibleRecord             func(context.Context, string) (Record, error)
	CrossSpaceEndpoint        func(context.Context, string) (CrossSpaceEndpoint, error)
	MissingRequiredFormFields func(context.Context, int64, string, map[string]json.RawMessage) ([]string, error)
	PrepareCreation           func(context.Context, int64, CreateRecordInput) (Record, error)
	CheckProspectiveAudience  func(context.Context, Record) error
}

type CellRules struct {
	NormalizeTitle     func(string) (string, error)
	NormalizeAssignees func([]string) ([]string, error)
	NormalizeSchedule  func(*Schedule) (*Schedule, error)
}

// Collaborators delegates project and identity facts to their owning contexts.
type Collaborators struct {
	CellRules                 CellRules
	Execution                 ExecutionCollaborators
	RejectAutomationExecution func(context.Context, Actor) error
	AuthorizeRecordForm       func(context.Context, *sql.Tx, Actor, string) (int64, error)
	LoadAccess                func(context.Context, *sql.Tx, Actor, string) (ProjectAccess, error)
	LoadMemberDirectory       func(context.Context, *sql.Tx, string, string) ([]Member, error)
	LoadCrossSpaceRelation    func(context.Context, *sql.Tx, string, string) (CrossSpaceRelation, error)
}
