package crossspacecontract

import (
	"context"
	"database/sql"
)

const (
	CrossSpaceSyncSourceToTarget = "source_to_target"
	CrossSpaceSyncTargetToSource = "target_to_source"
)

type CrossSpaceSyncField struct {
	ID      string                 `json:"id"`
	Name    string                 `json:"name"`
	Kind    string                 `json:"kind"`
	Options []CrossSpaceSyncOption `json:"options,omitempty"`
}

type CrossSpaceSyncWorkflow struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type CrossSpaceSyncFieldMapping struct {
	SourceFieldID string            `json:"sourceFieldId"`
	TargetFieldID string            `json:"targetFieldId"`
	Options       map[string]string `json:"options,omitempty"`
}

type CrossSpaceSyncGrantInput struct {
	ExpectedRevision int64    `json:"expectedRevision"`
	Enabled          bool     `json:"enabled"`
	WorkflowIDs      []string `json:"workflowIds"`
	FieldIDs         []string `json:"fieldIds"`
}

type CrossSpaceSyncRuleInput struct {
	ExpectedRevision      int64                        `json:"expectedRevision"`
	ExpectedGrantRevision int64                        `json:"expectedGrantRevision"`
	Enabled               bool                         `json:"enabled"`
	Mappings              []CrossSpaceSyncFieldMapping `json:"mappings"`
}

type CrossSpaceSyncGrant struct {
	Revision    int64                 `json:"revision"`
	Enabled     bool                  `json:"enabled"`
	Current     bool                  `json:"current"`
	WorkflowIDs []string              `json:"workflowIds,omitempty"`
	Fields      []CrossSpaceSyncField `json:"fields,omitempty"`
}

type CrossSpaceSyncRule struct {
	Revision      int64                        `json:"revision"`
	GrantRevision int64                        `json:"grantRevision"`
	Enabled       bool                         `json:"enabled"`
	Mappings      []CrossSpaceSyncFieldMapping `json:"mappings,omitempty"`
}

type CrossSpaceSyncDirection struct {
	Direction       string                   `json:"direction"`
	SourceSpaceID   string                   `json:"sourceSpaceId"`
	TargetSpaceID   string                   `json:"targetSpaceId"`
	Grant           CrossSpaceSyncGrant      `json:"grant"`
	Rule            CrossSpaceSyncRule       `json:"rule"`
	Effective       bool                     `json:"effective"`
	SourceFields    []CrossSpaceSyncField    `json:"sourceFields,omitempty"`
	SourceWorkflows []CrossSpaceSyncWorkflow `json:"sourceWorkflows,omitempty"`
	TargetFields    []CrossSpaceSyncField    `json:"targetFields,omitempty"`
}

type CrossSpaceSyncOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
}

// SyncCatalog is the visible field and workflow projection under a pinned definition.
type SyncCatalog struct {
	Revision  int64
	Fields    []CrossSpaceSyncField
	Workflows []CrossSpaceSyncWorkflow
}

const (
	CrossSpaceFlowStatusTransition = "status_transition"
	CrossSpaceFlowNodeActivated    = "node_activated"
	CrossSpaceFlowNodeCompleted    = "node_completed"
	CrossSpaceFlowPrerequisite     = "prerequisite"
)

type CrossSpaceFlowItem struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Automatic bool   `json:"automatic,omitempty"`
}

type CrossSpaceFlowWorkflow struct {
	ID          string                     `json:"id"`
	Name        string                     `json:"name"`
	Statuses    []CrossSpaceFlowItem       `json:"statuses,omitempty"`
	Transitions []CrossSpaceFlowTransition `json:"transitions,omitempty"`
	Nodes       []CrossSpaceFlowItem       `json:"nodes,omitempty"`
}

type CrossSpaceFlowSource struct {
	WorkflowID   string `json:"workflowId"`
	Kind         string `json:"kind"`
	FromStatusID string `json:"fromStatusId,omitempty"`
	ToStatusID   string `json:"toStatusId,omitempty"`
	NodeID       string `json:"nodeId,omitempty"`
}

type CrossSpaceFlowTarget struct {
	WorkflowID   string `json:"workflowId"`
	FromStatusID string `json:"fromStatusId,omitempty"`
	ToStatusID   string `json:"toStatusId,omitempty"`
	NodeID       string `json:"nodeId,omitempty"`
}

type CrossSpaceFlowRule struct {
	ID     string               `json:"id,omitempty"`
	Name   string               `json:"name"`
	Mode   string               `json:"mode,omitempty"`
	Source CrossSpaceFlowSource `json:"source"`
	Target CrossSpaceFlowTarget `json:"target"`
}

type CrossSpaceFlowGrantInput struct {
	ExpectedRevision int64    `json:"expectedRevision"`
	Enabled          bool     `json:"enabled"`
	WorkflowIDs      []string `json:"workflowIds"`
}

type CrossSpaceFlowRulesInput struct {
	ExpectedRevision      int64                `json:"expectedRevision"`
	ExpectedGrantRevision int64                `json:"expectedGrantRevision"`
	Enabled               bool                 `json:"enabled"`
	Rules                 []CrossSpaceFlowRule `json:"rules"`
}

type CrossSpaceFlowGrant struct {
	Revision    int64                    `json:"revision"`
	Enabled     bool                     `json:"enabled"`
	Current     bool                     `json:"current"`
	WorkflowIDs []string                 `json:"workflowIds,omitempty"`
	Workflows   []CrossSpaceFlowWorkflow `json:"-"`
}

type CrossSpaceFlowRules struct {
	Revision      int64                `json:"revision"`
	GrantRevision int64                `json:"grantRevision"`
	Enabled       bool                 `json:"enabled"`
	Rules         []CrossSpaceFlowRule `json:"rules,omitempty"`
}

type CrossSpaceFlowDirection struct {
	Direction                   string                   `json:"direction"`
	SourceSpaceID               string                   `json:"sourceSpaceId"`
	TargetSpaceID               string                   `json:"targetSpaceId"`
	Grant                       CrossSpaceFlowGrant      `json:"grant"`
	Rule                        CrossSpaceFlowRules      `json:"rule"`
	Effective                   bool                     `json:"effective"`
	SourceWorkflows             []CrossSpaceFlowWorkflow `json:"sourceWorkflows,omitempty"`
	TargetWorkflows             []CrossSpaceFlowWorkflow `json:"targetWorkflows,omitempty"`
	PrerequisiteTargetWorkflows []CrossSpaceFlowWorkflow `json:"prerequisiteTargetWorkflows,omitempty"`
}

type CrossSpaceFlowTransition struct {
	From string `json:"from"`
	To   string `json:"to"`
}

// FlowCatalog records workflow capabilities separately for incoming and outgoing synchronization.
type FlowCatalog struct {
	Revision                    int64
	Workflows                   []CrossSpaceFlowWorkflow
	TargetWorkflows             []CrossSpaceFlowWorkflow
	PrerequisiteTargetWorkflows []CrossSpaceFlowWorkflow
}

const (
	CrossSpaceNodeSyncAssignees            = "assignees"
	CrossSpaceNodeSyncAssigneesAndSchedule = "assignees_and_schedule"
	maxCrossSpaceNodeSyncEntries           = 80
)

type CrossSpaceNodeSyncNodeRef struct {
	WorkflowID string `json:"workflowId"`
	NodeID     string `json:"nodeId"`
}

type CrossSpaceNodeSyncGrantNode struct {
	CrossSpaceNodeSyncNodeRef
	IncludeSchedule bool `json:"includeSchedule"`
}

type CrossSpaceNodeSyncRule struct {
	ID               string                       `json:"id,omitempty"`
	Name             string                       `json:"name"`
	Source           CrossSpaceNodeSyncNodeRef    `json:"source"`
	Target           CrossSpaceNodeSyncNodeRef    `json:"target"`
	TargetRoleID     string                       `json:"targetRoleId,omitempty"`
	Mode             string                       `json:"mode"`
	TargetAssignment CrossSpaceNodeSyncAssignment `json:"-"`
}

type CrossSpaceNodeSyncGrantInput struct {
	ExpectedRevision           int64                         `json:"expectedRevision"`
	ExpectedDefinitionRevision int64                         `json:"expectedDefinitionRevision"`
	Enabled                    bool                          `json:"enabled"`
	Nodes                      []CrossSpaceNodeSyncGrantNode `json:"nodes,omitzero"`
}

type CrossSpaceNodeSyncRulesInput struct {
	ExpectedRevision           int64                    `json:"expectedRevision"`
	ExpectedGrantRevision      int64                    `json:"expectedGrantRevision"`
	ExpectedDefinitionRevision int64                    `json:"expectedDefinitionRevision"`
	Enabled                    bool                     `json:"enabled"`
	Rules                      []CrossSpaceNodeSyncRule `json:"rules,omitzero"`
}

type CrossSpaceNodeSyncCatalogRole struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Multiple bool   `json:"multiple,omitempty"`
}

type CrossSpaceNodeSyncCatalogNode struct {
	CrossSpaceNodeSyncNodeRef
	WorkflowName string                          `json:"workflowName"`
	NodeName     string                          `json:"nodeName"`
	AssigneeMode string                          `json:"assigneeMode"`
	Milestone    bool                            `json:"milestone,omitempty"`
	TargetRoles  []CrossSpaceNodeSyncCatalogRole `json:"targetRoles,omitempty"`
	Assignment   CrossSpaceNodeSyncAssignment    `json:"-"`
}

type CrossSpaceNodeSyncGrant struct {
	Revision int64                          `json:"revision"`
	Enabled  bool                           `json:"enabled"`
	Current  bool                           `json:"current"`
	Nodes    []CrossSpaceNodeSyncGrantNode  `json:"nodes,omitempty"`
	Scopes   []CrossSpaceNodeSyncGrantScope `json:"-"`
}

type CrossSpaceNodeSyncGrantScope struct {
	CrossSpaceNodeSyncGrantNode
	Assignment CrossSpaceNodeSyncAssignment `json:"assignment"`
}

// Labels may change without requiring consent. Roles and their cardinality may not.
type CrossSpaceNodeSyncAssignment struct {
	Mode      string                             `json:"mode"`
	Roles     []CrossSpaceNodeSyncAssignmentRole `json:"roles,omitempty"`
	Milestone bool                               `json:"milestone,omitempty"`
}

type CrossSpaceNodeSyncAssignmentRole struct {
	ID       string `json:"id"`
	Multiple bool   `json:"multiple,omitempty"`
}

type CrossSpaceNodeSyncRules struct {
	Revision      int64                    `json:"revision"`
	GrantRevision int64                    `json:"grantRevision"`
	Enabled       bool                     `json:"enabled"`
	Rules         []CrossSpaceNodeSyncRule `json:"rules,omitempty"`
}

type CrossSpaceNodeSyncDirection struct {
	Direction          string                          `json:"direction"`
	SourceSpaceID      string                          `json:"sourceSpaceId"`
	TargetSpaceID      string                          `json:"targetSpaceId"`
	DefinitionRevision int64                           `json:"definitionRevision"`
	Grant              CrossSpaceNodeSyncGrant         `json:"grant"`
	Rule               CrossSpaceNodeSyncRules         `json:"rule"`
	Effective          bool                            `json:"effective"`
	SourceNodes        []CrossSpaceNodeSyncCatalogNode `json:"sourceNodes,omitempty"`
	TargetNodes        []CrossSpaceNodeSyncCatalogNode `json:"targetNodes,omitempty"`
}

// NodeSyncCatalog records published node and assignment capabilities.
type NodeSyncCatalog struct {
	Revision int64
	Nodes    []CrossSpaceNodeSyncCatalogNode
	ByRef    map[CrossSpaceNodeSyncNodeRef]CrossSpaceNodeSyncCatalogNode
}

// SyncCollaborators resolve definition catalogs in the caller's transaction.
type SyncCollaborators struct {
	LoadSyncCatalog     func(context.Context, *sql.Tx, string, CrossSpaceRelationEndpoint) (SyncCatalog, error)
	LoadFlowCatalog     func(context.Context, *sql.Tx, string, CrossSpaceRelationEndpoint) (FlowCatalog, error)
	LoadNodeSyncCatalog func(context.Context, *sql.Tx, string, CrossSpaceRelationEndpoint) (NodeSyncCatalog, error)
}

// SyncEndpoints returns the direction's sending and receiving endpoints.
func SyncEndpoints(relation CrossSpaceRelation, direction string) (CrossSpaceRelationEndpoint, CrossSpaceRelationEndpoint) {
	if direction == CrossSpaceSyncTargetToSource {
		return relation.Target, relation.Source
	}
	return relation.Source, relation.Target
}
