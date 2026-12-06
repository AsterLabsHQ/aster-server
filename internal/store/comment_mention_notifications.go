package store

import (
	"context"
	"database/sql"
	"errors"

	"ones.local/backend/internal/notificationkit"
)

func appendCommentMentionNotificationsForEvent(ctx context.Context, tx *sql.Tx, event eventEnvelope) error {
	if event.Type != recordCommentMentionedEvent {
		return nil
	}
	data, ok := event.Data.(recordCommentMentionEventData)
	if !ok || event.Resource.Type != "work_item" || !ValidWorkItemID(event.Resource.ID) ||
		!validRecordCommentID(data.CommentID) || data.CommentRevision < 1 || len(data.MentionMemberIDs) == 0 ||
		ValidateRecordCommentMentionIDs(event.Actor.MemberID, data.MentionMemberIDs) != nil {
		return errors.New("invalid comment mention notification event")
	}
	writer := notificationWriterFrom(ctx).AppendCommentMention
	if writer == nil {
		return nil
	}
	return writer(ctx, tx, notificationkit.CommentMentionWrite{Event: notificationEvent(event), RecordID: event.Resource.ID,
		CommentID: data.CommentID, CommentRevision: data.CommentRevision, MemberIDs: data.MentionMemberIDs})
}
