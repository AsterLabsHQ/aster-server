package crossspacecontract

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"
	"strings"
	"unicode/utf8"

	"ones.local/backend/internal/platform/errs"
)

const (
	RelationPending = "pending"
	RelationActive  = "active"
	RelationRevoked = "revoked"
)

// CrossSpaceRelationEndpoint is one project's work item type, which defines that type itself.
type CrossSpaceRelationEndpoint struct {
	SpaceID     string   `json:"spaceId"`
	ProjectID   string   `json:"projectId"`
	TypeID      string   `json:"typeId"`
	WorkflowIDs []string `json:"workflowIds,omitempty"`
}

type CrossSpaceRelation struct {
	ID          string                     `json:"id"`
	Name        string                     `json:"name"`
	ReverseName string                     `json:"reverseName"`
	Source      CrossSpaceRelationEndpoint `json:"source"`
	Target      CrossSpaceRelationEndpoint `json:"target"`
	SourceMax   *int                       `json:"sourceMax,omitempty"`
	TargetMax   *int                       `json:"targetMax,omitempty"`
	State       string                     `json:"state"`
	Revision    int64                      `json:"revision"`
}

type CreateCrossSpaceRelationInput struct {
	Name        string                     `json:"name"`
	ReverseName string                     `json:"reverseName"`
	Source      CrossSpaceRelationEndpoint `json:"source"`
	Target      CrossSpaceRelationEndpoint `json:"target"`
	SourceMax   *int                       `json:"sourceMax,omitempty"`
	TargetMax   *int                       `json:"targetMax,omitempty"`
}

// NormalizeRelationInput validates a proposal and canonicalizes both workflow ranges.
func NormalizeRelationInput(spaceID string, input *CreateCrossSpaceRelationInput) error {
	input.Name = strings.TrimSpace(input.Name)
	input.ReverseName = strings.TrimSpace(input.ReverseName)
	if !ValidText(input.Name, 120) || !ValidText(input.ReverseName, 120) || input.Source.SpaceID != spaceID ||
		input.Source.SpaceID == input.Target.SpaceID ||
		(input.SourceMax != nil && (*input.SourceMax < 1 || *input.SourceMax > 10000)) ||
		(input.TargetMax != nil && (*input.TargetMax < 1 || *input.TargetMax > 10000)) {
		return errs.Invalid("invalid_cross_space_relation", "请填写关系名称、两个不同的空间及有效的关联上限")
	}
	for _, endpoint := range []*CrossSpaceRelationEndpoint{&input.Source, &input.Target} {
		if !ValidIdentifier(endpoint.SpaceID) || !ValidIdentifier(endpoint.ProjectID) ||
			!ValidIdentifier(endpoint.TypeID) || !validRelationWorkflowIDs(endpoint.WorkflowIDs, 80) {
			return errs.Invalid("invalid_cross_space_relation_endpoint", "请选择有效的空间、项目、工作项类型及流程范围")
		}
		endpoint.WorkflowIDs = slices.Clone(endpoint.WorkflowIDs)
		slices.Sort(endpoint.WorkflowIDs)
	}
	return nil
}

func validRelationWorkflowIDs(ids []string, limit int) bool {
	if len(ids) > limit {
		return false
	}
	seen := make(map[string]bool, len(ids))
	for _, id := range ids {
		if !ValidIdentifier(id) || seen[id] {
			return false
		}
		seen[id] = true
	}
	return true
}

// ValidText validates a cross-space configuration label using the same limits as project definitions.
func ValidText(value string, max int) bool {
	return strings.TrimSpace(value) != "" && !strings.ContainsRune(value, 0) && utf8.RuneCountInString(value) <= max
}

// ScanRelation decodes the shared projection for a cross-space relationship.
func ScanRelation(row interface{ Scan(...any) error }) (CrossSpaceRelation, error) {
	var relation CrossSpaceRelation
	var sourceWorkflowIDs, targetWorkflowIDs []byte
	if err := row.Scan(&relation.ID, &relation.Name, &relation.ReverseName,
		&relation.Source.SpaceID, &relation.Source.ProjectID, &relation.Source.TypeID, &sourceWorkflowIDs,
		&relation.Target.SpaceID, &relation.Target.ProjectID, &relation.Target.TypeID, &targetWorkflowIDs,
		&relation.SourceMax, &relation.TargetMax, &relation.State, &relation.Revision); err != nil {
		return CrossSpaceRelation{}, err
	}
	if err := json.Unmarshal(sourceWorkflowIDs, &relation.Source.WorkflowIDs); err != nil {
		return CrossSpaceRelation{}, err
	}
	if err := json.Unmarshal(targetWorkflowIDs, &relation.Target.WorkflowIDs); err != nil {
		return CrossSpaceRelation{}, err
	}
	return relation, nil
}

// RelationCollaborators resolve their own domain's authorization and event facts in the caller's transaction.
type RelationCollaborators struct {
	LockTenantDirectory         func(ctx context.Context, tx *sql.Tx, tenantID string) error
	RequireSpaceAdmin           func(ctx context.Context, tx *sql.Tx, actor Actor, spaceID string) error
	RequireSpaceAccess          func(ctx context.Context, tx *sql.Tx, actor Actor, spaceID string) error
	RequireEndpointProjectAdmin func(ctx context.Context, tx *sql.Tx, actor Actor, endpoint CrossSpaceRelationEndpoint) error
	RequireProposalTargetRead   func(ctx context.Context, tx *sql.Tx, actor Actor, endpoint CrossSpaceRelationEndpoint) error
	ValidateEndpoint            func(ctx context.Context, tx *sql.Tx, actor Actor, endpoint CrossSpaceRelationEndpoint) error
	LockSpacePair               func(ctx context.Context, tx *sql.Tx, tenantID, sourceID, targetID string, activeOnly bool) error
	ShareActiveSpacePair        func(ctx context.Context, tx *sql.Tx, tenantID, sourceID, targetID string) error
	AppendEvent                 func(ctx context.Context, tx *sql.Tx, actor Actor, projectID, eventType, resourceType, resourceID string, revision int64, details map[string]any) error
}
