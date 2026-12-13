package model

import (
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
)

// ProjectEventResource identifies the audited resource for a project event.
type ProjectEventResource = eventmodel.ProjectEventResource

// RecordRolesChangedEventData carries work_item.roles_changed event payload
// along with the pre-update record snapshot needed for follower/cross-space fan-out.
type RecordRolesChangedEventData struct {
	RoleIDs []string `json:"roleIds"`
	Before  *Record  `json:"-"`
}

// RoleChangeEventPayload returns changed roles and any pre-update assignments
// shared by work-item notification and cross-space event consumers.
func RoleChangeEventPayload(data any) (roleIDs []string, previous map[string][]string, hasPrevious bool) {
	switch fields := data.(type) {
	case RecordRolesChangedEventData:
		if fields.Before != nil {
			return fields.RoleIDs, fields.Before.RoleAssignments, true
		}
		return fields.RoleIDs, nil, false
	case map[string][]string:
		return fields["roleIds"], nil, false
	case map[string]any:
		if ids, ok := fields["roleIds"].([]string); ok {
			return ids, nil, false
		}
	}
	return nil, nil, false
}

// RecordReviewIssueEventData carries work_item.review_issue_raised event payload
// shared by work-item, review and notification services.
type RecordReviewIssueEventData struct {
	WorkflowID    string `json:"workflowId"`
	NodeID        string `json:"nodeId"`
	IssueRecordID string `json:"issueRecordId"`
}

// DetailTreeQueryInput carries the resolved detail-tree query parameters executed
// inside the caller's read-only transaction.
type DetailTreeQueryInput struct {
	ProjectID      string
	Admin          bool
	ConfigRevision int64
	AnchorID       string
	AnchorTypeID   string
	FormID         string
	AnchorRevision WorkItemRevision
	View           configmodel.ProjectDetailRelatedView
	Config         configmodel.ProjectDefinition
	Query          RecordTreeQuery
}
