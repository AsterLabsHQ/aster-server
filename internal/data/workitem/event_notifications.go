package workitem

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configmodel"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	notificationtx "github.com/AsterLabsHQ/aster-server/internal/data/tx/notification"
)

// AppendEventNotificationsTx builds work-item notification facts under the
// visibility and assignment rules of the issuing transaction.
func AppendEventNotificationsTx(ctx context.Context, tx *sql.Tx, writer notificationtx.Writer,
	header notificationmodel.NotificationEvent, event eventmodel.ProjectEvent,
) error {
	// Write personal notifications before follower notifications so followers
	// who already receive a more specific notice for this event are deduplicated.
	if err := appendPersonalNotificationsForEvent(ctx, tx, writer, header, event); err != nil {
		return err
	}
	if err := appendFollowerNotificationsForEvent(ctx, tx, writer, header, event); err != nil {
		return err
	}
	switch event.Type {
	case eventmodel.RecordCommentMentionedEvent:
		return appendCommentMentionNotification(ctx, tx, writer, header, event)
	case eventmodel.RecordReviewIssueRaisedEvent:
		return appendReviewIssueNotification(ctx, tx, writer, header, event)
	}
	return nil
}

func appendCommentMentionNotification(ctx context.Context, tx *sql.Tx, writer notificationtx.Writer,
	header notificationmodel.NotificationEvent, event eventmodel.ProjectEvent,
) error {
	data, ok := event.Data.(workitemmodel.RecordCommentMentionEventData)
	if !ok || event.Resource.Type != "work_item" || !workitembiz.ValidWorkItemID(event.Resource.ID) ||
		!workitemmodel.ValidRecordCommentID(data.CommentID) || data.CommentRevision < 1 || len(data.MentionMemberIDs) == 0 ||
		workitemmodel.ValidateRecordCommentMentionIDs(event.Actor.MemberID, data.MentionMemberIDs) != nil {
		return errors.New("invalid comment mention notification event")
	}
	if writer.AppendCommentMention == nil {
		return nil
	}
	recipients := slices.DeleteFunc(slices.Clone(data.MentionMemberIDs), func(id string) bool {
		return slices.Contains(data.UnreadableMemberIDs, id)
	})
	if len(recipients) == 0 {
		return nil
	}
	return writer.AppendCommentMention(ctx, tx, notificationmodel.CommentMentionWrite{
		Event: header, RecordID: event.Resource.ID, CommentID: data.CommentID,
		CommentRevision: data.CommentRevision, MemberIDs: recipients,
	})
}

func appendReviewIssueNotification(ctx context.Context, tx *sql.Tx, writer notificationtx.Writer,
	header notificationmodel.NotificationEvent, event eventmodel.ProjectEvent,
) error {
	data, ok := event.Data.(workitemmodel.RecordReviewIssueEventData)
	if !ok || event.Resource.Type != "work_item" || !workitembiz.ValidWorkItemID(event.Resource.ID) || !workitembiz.ValidWorkItemID(data.IssueRecordID) ||
		!workitembiz.ConfigIdentifier.MatchString(data.WorkflowID) || !workitembiz.ConfigIdentifier.MatchString(data.NodeID) {
		return errors.New("invalid review issue notification event")
	}
	if writer.AppendReviewIssue == nil {
		return nil
	}
	return writer.AppendReviewIssue(ctx, tx, notificationtx.ReviewIssueWrite{
		Event: header, RecordID: event.Resource.ID, IssueRecordID: data.IssueRecordID,
		WorkflowID: data.WorkflowID, NodeID: data.NodeID,
		CanReadRestrictedNode: func(ctx context.Context, tx *sql.Tx, memberID, role string, raw []byte) (bool, error) {
			subject, err := authz.NewMemberSubject(event.TenantID, memberID)
			if err != nil {
				return false, err
			}
			return NotificationNodeLinkVisibleTx(ctx, tx, subject, event.ProjectID, event.Resource.ID, role, raw)
		},
	})
}

// NotificationNodeLinkVisibleTx applies current node visibility before linking a recipient.
func NotificationNodeLinkVisibleTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID, role string, raw json.RawMessage) (bool, error) {
	access := newRecordAccess(tx, workitembiz.Actor{Subject: subject}, projectID)
	access.admin, access.projectEditor = role == "admin", role == "editor"
	var node configmodel.ProjectWorkflowNode
	if err := json.Unmarshal(raw, &node); err != nil {
		return false, err
	}
	return memberNotificationNodeLinkVisible(ctx, access, recordID, node)
}

// NotificationRecycleLinkVisibleTx applies current recycle-bin work-item visibility.
func NotificationRecycleLinkVisibleTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, projectID, recordID, role string) (bool, error) {
	access := newRecordAccess(tx, workitembiz.Actor{Subject: subject}, projectID)
	access.admin, access.projectEditor = role == "admin", role == "editor"
	return followerRecycleLinkVisible(ctx, access, recordID)
}
