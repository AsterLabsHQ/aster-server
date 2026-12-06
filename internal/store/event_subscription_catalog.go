package store

import (
	"ones.local/backend/internal/eventkit"
	"ones.local/backend/internal/platform/errs"
)

type EventType = eventkit.EventType
type SubscriptionEventResource = eventkit.SubscriptionEventResource
type SubscriptionEventActor = eventkit.SubscriptionEventActor
type SubscriptionEvent = eventkit.SubscriptionEvent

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

func EventCatalog() []EventType { return eventkit.EventCatalog() }

func isCrossSpaceLinkEvent(eventType string) bool { return eventkit.IsCrossSpaceLinkEvent(eventType) }

func isRecordRecycleEvent(eventType string) bool { return eventkit.IsRecordRecycleEvent(eventType) }

func isRecordReviewElementEvent(eventType string) bool {
	return eventkit.IsRecordReviewElementEvent(eventType)
}

func normalizeSubscriptionEventTypes(types []string) ([]string, error) {
	normalized, err := eventkit.NormalizeSubscriptionEventTypes(types)
	if known, ok := errs.As(err); ok {
		return nil, invalid(known.Code, known.Message)
	}
	return normalized, err
}

func projectSubscriptionEvent(payload []byte) (SubscriptionEvent, error) {
	return eventkit.ProjectSubscriptionEvent(payload)
}

func projectScopedSubscriptionEvent(payload []byte, tenantID, projectID, id, eventType string) (SubscriptionEvent, error) {
	return eventkit.ProjectScopedSubscriptionEvent(payload, tenantID, projectID, id, eventType)
}

func projectCustomerSubscriptionEvent(payload []byte, tenantID, projectID, id, eventType string) (SubscriptionEvent, error) {
	return eventkit.ProjectCustomerSubscriptionEvent(payload, tenantID, projectID, id, eventType)
}
