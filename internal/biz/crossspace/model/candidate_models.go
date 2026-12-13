package model

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
)

const MaxFieldsPerType = 40

type ProjectCrossSpaceFieldDefinition struct {
	ID               string   `json:"id"`
	Name             string   `json:"name"`
	Contexts         []string `json:"contexts"`
	RequiredOnCreate bool     `json:"requiredOnCreate,omitempty"`
	WorkflowIDs      []string `json:"workflowIds,omitempty"`
}

func (field ProjectCrossSpaceFieldDefinition) Applies(formContext, workflowID string) bool {
	return slices.Contains(field.Contexts, formContext) &&
		(len(field.WorkflowIDs) == 0 || slices.Contains(field.WorkflowIDs, workflowID))
}

type CrossSpaceFieldCandidateQueryInput struct {
	Search         string
	WorkflowID     string
	BusinessLineID string
	SourceTitle    string
	SourceValues   map[string]json.RawMessage
	SourceLinks    map[string][]CrossSpaceFieldValue
	Limit          int
	Cursor         string
}

type RecordLinkEndpoint struct {
	ID               string                     `json:"id"`
	TypeID           string                     `json:"typeId"`
	Title            string                     `json:"title"`
	Status           string                     `json:"status"`
	StatusLabel      string                     `json:"statusLabel,omitempty"`
	Revision         int64                      `json:"revision"`
	WorkItemRevision string                     `json:"-"`
	Values           map[string]json.RawMessage `json:"values,omitempty"`
}

type CrossSpaceRecordEndpoint struct {
	RecordLinkEndpoint
	ProjectID             string   `json:"projectId"`
	ProjectName           string   `json:"projectName"`
	SpaceID               string   `json:"spaceId"`
	TypeName              string   `json:"typeName,omitempty"`
	PathSourceRelationIDs []string `json:"pathSourceRelationIds,omitempty"`
	RequiresAdjustment    bool     `json:"requiresAdjustment,omitempty"`
}

type CrossSpaceCandidatePage struct {
	Items                     []CrossSpaceRecordEndpoint  `json:"items"`
	NextCursor                string                      `json:"nextCursor,omitempty"`
	ViewGuard                 *CrossSpaceRelatedViewGuard `json:"viewGuard,omitempty"`
	AdjustmentSearchAvailable bool                        `json:"adjustmentSearchAvailable"`
}

type CrossSpaceRelatedViewGuard struct {
	ViewID                                  string `json:"viewId"`
	SourceID                                string `json:"sourceId"`
	Snapshot                                string `json:"snapshot"`
	ExpectedConfigRevision                  int64  `json:"expectedConfigRevision"`
	ExpectedCrossSpaceFieldBindingsRevision int64  `json:"expectedCrossSpaceFieldBindingsRevision"`
	ExpectedRelationRevision                int64  `json:"expectedRelationRevision"`
}

func (guard CrossSpaceRelatedViewGuard) Validate() error {
	if !ValidIdentifier(guard.ViewID) || !ValidIdentifier(guard.SourceID) ||
		len(guard.Snapshot) != base64.RawURLEncoding.EncodedLen(sha256.Size) || guard.ExpectedConfigRevision < 1 ||
		guard.ExpectedCrossSpaceFieldBindingsRevision < 1 || guard.ExpectedRelationRevision < 1 {
		return errs.Invalid("invalid_cross_space_view_guard", "请选择有效的跨空间关联视图及其配置版本")
	}
	if snapshot, err := base64.RawURLEncoding.Strict().DecodeString(guard.Snapshot); err != nil || len(snapshot) != sha256.Size {
		return errs.Invalid("invalid_cross_space_view_guard", "请选择有效的跨空间关联视图及其配置版本")
	}
	return nil
}

type CreateRecordCrossSpaceRelatedView struct {
	AnchorProjectID string `json:"anchorProjectId"`
	AnchorRecordID  string `json:"anchorRecordId"`
	CrossSpaceRelatedViewGuard
}

func (input CreateRecordCrossSpaceRelatedView) ValidateForProject(projectID string) error {
	if !ValidIdentifier(input.AnchorProjectID) || !platformid.IsValidUUIDv7(input.AnchorRecordID) || input.AnchorProjectID == projectID {
		return errs.Invalid("invalid_cross_space_view_guard", "请选择其他项目的有效关联视图工作项")
	}
	return input.Validate()
}
