package store

import (
	"context"
	"encoding/json"
	"slices"
)

const MaxRecordCommentMentions = 20

type recordCommentMentionEventData struct {
	CommentID        string   `json:"commentId"`
	CommentRevision  int64    `json:"commentRevision"`
	MentionMemberIDs []string `json:"mentionMemberIds"`
	firstRecipients  []string
}

// ValidateRecordCommentMentionIDs validates the shape of a set of mentions.
// The actual members and their read access are checked in the comment transaction.
func ValidateRecordCommentMentionIDs(memberID string, ids []string) error {
	if !validDefinitionIDs(ids, MaxRecordCommentMentions) || slices.Contains(ids, memberID) {
		return invalid("invalid_record_comment_mentions", "最多可提及 20 位不同成员，且不能提及自己")
	}
	return nil
}

func normalizeRecordCommentMentionIDs(memberID string, ids []string) ([]string, error) {
	if err := ValidateRecordCommentMentionIDs(memberID, ids); err != nil {
		return nil, err
	}
	order := slices.Clone(ids)
	slices.Sort(order)
	return order, nil
}

func (access recordAccess) requireRecordCommentMentionTargets(ctx context.Context, recordID string, ids []string) error {
	if len(ids) == 0 {
		return nil
	}
	// The author can read this item, but other project members may have
	// different roles or audience grants. Lock the relevant policy groups once.
	var groups []byte
	if err := access.tx.QueryRowContext(ctx, `SELECT to_jsonb(kind.read_group_ids || `+recordAudienceGroupIDsSQL+`)
		FROM records r JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (r.tenant_id,r.project_id,r.id)=($1,$2,$3)`, access.actor.TenantID, access.projectID, recordID).Scan(&groups); err != nil {
		return err
	}
	var groupIDs []string
	if err := json.Unmarshal(groups, &groupIDs); err != nil {
		return err
	}
	if err := access.lockRecordVisibilityGroups(ctx, groupIDs); err != nil {
		return err
	}
	var allowed int
	err := access.tx.QueryRowContext(ctx, `SELECT count(*) FROM records item
		JOIN project_members membership ON (membership.tenant_id,membership.project_id)=(item.tenant_id,item.project_id)
		JOIN tenant_members member ON (member.tenant_id,member.id)=(membership.tenant_id,membership.member_id)
		LEFT JOIN users account ON account.id=member.user_id
		WHERE (item.tenant_id,item.project_id,item.id)=($1,$2,$3) AND membership.member_id=ANY($4::text[])
			AND member.disabled_at IS NULL AND (member.user_id IS NULL OR account.status='active')
			AND `+recordVisibilitySQL("item", "member.id", "membership.role='admin'"),
		access.actor.TenantID, access.projectID, recordID, ids).Scan(&allowed)
	if err == nil && allowed != len(ids) {
		return invalidRecordCommentMentionTarget()
	}
	return err
}

func invalidRecordCommentMentionTarget() error {
	return invalid("invalid_record_comment_mentions", "被提及的人须为能够读取此工作项的有效项目成员")
}

func (access recordAccess) saveRecordCommentMentions(ctx context.Context, previous []string, item RecordComment) (recordCommentMentionEventData, error) {
	var event recordCommentMentionEventData
	desired := item.MentionMemberIDs
	if slices.Equal(previous, desired) {
		return event, nil
	}
	tx, tenantID, projectID := access.tx, access.actor.TenantID, access.projectID
	_, err := tx.ExecContext(ctx, `UPDATE record_comment_mentions
		SET removed_at=CASE WHEN member_id=ANY($5::text[]) THEN NULL ELSE GREATEST(first_mentioned_at,statement_timestamp()) END
		WHERE (tenant_id,project_id,record_id,comment_id)=($1,$2,$3,$4)
			AND (removed_at IS NULL) IS DISTINCT FROM (member_id=ANY($5::text[]))`,
		tenantID, projectID, item.RecordID, item.ID, desired)
	if err != nil {
		return event, err
	}
	added := slices.DeleteFunc(slices.Clone(desired), func(id string) bool { return slices.Contains(previous, id) })
	if len(added) == 0 {
		return event, nil
	}
	// Reactivations are changes to the current selection, but never create a
	// second receipt. The lifetime relation is the authority even if a receipt
	// is later removed.
	first, err := queryRows(ctx, tx, scanMemberNotificationScopeID, `INSERT INTO record_comment_mentions
		(tenant_id,project_id,record_id,comment_id,member_id,first_mentioned_revision)
		SELECT $1,$2,$3,$4,member_id,$6 FROM unnest($5::text[]) AS input(member_id)
		ON CONFLICT (tenant_id,project_id,record_id,comment_id,member_id) DO NOTHING
		RETURNING member_id`, tenantID, projectID, item.RecordID, item.ID, added, item.Revision)
	if err != nil {
		return event, err
	}
	slices.Sort(first)
	return recordCommentMentionEventData{
		CommentID: item.ID, CommentRevision: item.Revision, MentionMemberIDs: added, firstRecipients: first,
	}, nil
}

func (access recordAccess) appendRecordCommentMentionEvent(ctx context.Context, recordID string, data recordCommentMentionEventData) error {
	if len(data.MentionMemberIDs) == 0 {
		return nil
	}
	resource := eventResource{Type: "work_item", ID: recordID}
	if err := access.tx.QueryRowContext(ctx, `SELECT revision FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		access.actor.TenantID, access.projectID, recordID).Scan(&resource.Revision); err != nil {
		return err
	}
	return appendEvent(ctx, access.tx, access.actor, access.projectID, recordCommentMentionedEvent, resource, data)
}
