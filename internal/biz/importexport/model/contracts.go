// Package model defines the transaction-bound collaborators of the import domain.
package model

import (
	"context"
	"encoding/json"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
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
	ID       string `json:"id"`
	Label    string `json:"label"`
	Disabled bool   `json:"disabled,omitempty"`
	ParentID string `json:"parentId,omitempty"`
}

type Field struct {
	ID                  string
	Name                string
	Kind                string
	Required            bool
	Options             []Option
	ReadRoleIDs         []string
	WriteRoleIDs        []string
	ReadGroupIDs        []string
	WriteGroupIDs       []string
	ValidateValue       func(json.RawMessage) error
	ValidateUpdateValue func(json.RawMessage) error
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

type CreateRecordInput struct {
	TypeID                string
	Title                 string
	Values                map[string]json.RawMessage
	OwnerID               string
	AssigneeIDs           []string
	Schedule              *Schedule
	InitialLinks          []CreateRecordInitialLink
	CrossSpaceFieldValues map[string][]CrossSpaceFieldValue
}

type UpdateRecordInput struct {
	TypeID      string
	RecordID    string
	DisplayCode string
	Title       *string
	Values      map[string]json.RawMessage
	AssigneeIDs []string
	Schedule    *Schedule
}

type UpdateRecordResult struct {
	RecordID string
	Changed  bool
	Digest   string
	Rejected error
}

// UpdateBatch binds visible targets and their commands to one transaction.
type UpdateBatch struct {
	Records        map[string]Record
	Codes          map[string]string
	PrepareUpdates func(context.Context, int64, []UpdateRecordInput) ([]UpdateRecordResult, error)
	UpdateRecord   func(context.Context, int64, string, UpdateRecordInput) (UpdateRecordResult, error)
}

type Member struct {
	ID    string
	Login string
}

type Record struct {
	ID          string
	TypeID      string
	Title       string
	Values      map[string]json.RawMessage
	AssigneeIDs []string
	Schedule    *Schedule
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
	Admin                     bool
	CheckCreatable            func(context.Context, string) error
	CheckReadScope            func(context.Context) error
	CheckTypeAccessible       func(context.Context, string) error
	Definition                func(context.Context, int64, string) (Definition, error)
	AllowsField               func(context.Context, string, Field, bool) (bool, error)
	CanReadPeerType           func(context.Context, WorkItemType) (bool, error)
	CanReadFilterField        func(context.Context, Relation) (bool, error)
	CrossSpacePeers           func(context.Context, string) (map[string]CrossSpacePeer, error)
	VisibleRecord             func(context.Context, string) (Record, error)
	LoadUpdateBatch           func(context.Context, []UpdateRecordInput, map[string]bool) (UpdateBatch, error)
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
