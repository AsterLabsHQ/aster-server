package store

import "ones.local/backend/internal/eventkit"

const (
	recordBusinessLineChangedEvent   = eventkit.RecordBusinessLineChangedEvent
	recordAssigneesChangedEvent      = eventkit.RecordAssigneesChangedEvent
	recordFollowedEvent              = eventkit.RecordFollowedEvent
	recordUnfollowedEvent            = eventkit.RecordUnfollowedEvent
	recordCommentMentionedEvent      = eventkit.RecordCommentMentionedEvent
	recordRolesChangedEvent          = eventkit.RecordRolesChangedEvent
	recordRoleAppearanceChangedEvent = eventkit.RecordRoleAppearanceChangedEvent
	recordDeletedEvent               = eventkit.RecordDeletedEvent
	recordRecoveredEvent             = eventkit.RecordRecoveredEvent
	recordPlanBaselineCreatedEvent   = eventkit.RecordPlanBaselineCreatedEvent
	recordPlanBaselineDeletedEvent   = eventkit.RecordPlanBaselineDeletedEvent
	recordReviewElementTrimmedEvent  = eventkit.RecordReviewElementTrimmedEvent
	recordReviewElementAddedEvent    = eventkit.RecordReviewElementAddedEvent
	recordReviewIssueRaisedEvent     = eventkit.RecordReviewIssueRaisedEvent
	recordImportCompletedEvent       = eventkit.RecordImportCompletedEvent
)

type recordReviewIssueEventData struct {
	WorkflowID    string `json:"workflowId"`
	NodeID        string `json:"nodeId"`
	IssueRecordID string `json:"issueRecordId"`
}
