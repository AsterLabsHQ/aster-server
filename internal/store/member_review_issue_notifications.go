package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/notificationkit"
)

func appendReviewIssueNotificationsForEvent(ctx context.Context, tx *sql.Tx, event eventEnvelope) error {
	if event.Type != recordReviewIssueRaisedEvent {
		return nil
	}
	data, ok := event.Data.(recordReviewIssueEventData)
	if !ok || event.Resource.Type != "work_item" || !ValidWorkItemID(event.Resource.ID) || !ValidWorkItemID(data.IssueRecordID) ||
		!configIdentifier.MatchString(data.WorkflowID) || !configIdentifier.MatchString(data.NodeID) {
		return errors.New("invalid review issue notification event")
	}
	writer := notificationWriterFrom(ctx).AppendReviewIssue
	if writer == nil {
		return nil
	}
	input := notificationkit.ReviewIssueWrite{Event: notificationEvent(event), RecordID: event.Resource.ID,
		IssueRecordID: data.IssueRecordID, WorkflowID: data.WorkflowID, NodeID: data.NodeID}
	input.CanReadRestrictedNode = func(ctx context.Context, tx *sql.Tx, memberID, role string, raw []byte) (bool, error) {
		var node ProjectWorkflowNode
		if err := json.Unmarshal(raw, &node); err != nil {
			return false, err
		}
		access := newRecordAccess(tx, Principal{TenantID: event.TenantID, MemberID: memberID}, event.ProjectID)
		access.projectEditor = role == "editor"
		return memberNotificationNodeLinkVisible(ctx, access, event.Resource.ID, node)
	}
	return writer(ctx, tx, input)
}
