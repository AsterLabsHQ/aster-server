package workitem

import (
	"context"
	"database/sql"
	"encoding/json"

	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	workitemmodel "github.com/AsterLabsHQ/aster-server/internal/biz/workitem/model"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
)

// Removal and a subsequent rejoin must not revive a member's old reactions.
func ClearMemberCommentReactionsTx(ctx context.Context, tx *sql.Tx, tenantID, projectID, memberID string) error {
	_, err := tx.ExecContext(ctx, `DELETE FROM record_comment_reactions
		WHERE (tenant_id,project_id,member_id)=($1,$2,$3)`, tenantID, projectID, memberID)
	return err
}

func (s *Service) SetRecordCommentReaction(ctx context.Context, actor workitembiz.Actor, projectID, recordID, commentID, key string, add bool) ([]workitembiz.RecordCommentReaction, error) {
	if !workitembiz.ValidRecordCommentID(commentID) {
		return nil, invalid("invalid_identifier", "请选择有效的评论标识")
	}
	if !workitemmodel.ValidRecordCommentReactionKey(key) {
		return nil, invalid("invalid_comment_reaction", "请选择有效的评论表情")
	}
	var result []workitembiz.RecordCommentReaction
	err := s.writeRecordComment(ctx, actor, projectID, recordID, func(access recordAccess) error {
		// The item lock also fences concurrent deletion. Reactions have no edit revision.
		var live bool
		if err := access.tx.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM record_comments
			WHERE (tenant_id,project_id,record_id,id)=($1,$2,$3,$4::uuid) AND deleted_at IS NULL)`,
			actor.TenantID(), projectID, recordID, commentID).Scan(&live); err != nil {
			return err
		}
		if !live {
			return missing("record_comment_not_found", "评论不存在或无法访问")
		}
		if add {
			if _, err := access.tx.ExecContext(ctx, `INSERT INTO record_comment_reactions
				(tenant_id,project_id,record_id,comment_id,reaction_key,member_id)
				VALUES ($1,$2,$3,$4::uuid,$5,$6) ON CONFLICT DO NOTHING`,
				actor.TenantID(), projectID, recordID, commentID, key, actor.MemberID()); err != nil {
				return err
			}
		} else {
			if _, err := access.tx.ExecContext(ctx, `DELETE FROM record_comment_reactions
				WHERE (tenant_id,project_id,record_id,comment_id,reaction_key,member_id)=($1,$2,$3,$4::uuid,$5,$6)`,
				actor.TenantID(), projectID, recordID, commentID, key, actor.MemberID()); err != nil {
				return err
			}
		}
		reactions, err := access.commentReactions(ctx, recordID, []string{commentID})
		if err != nil {
			return err
		}
		result = sliceOrEmpty(reactions[commentID])
		return nil
	})
	if err != nil {
		return nil, err
	}
	return result, nil
}

func (access recordAccess) commentReactions(ctx context.Context, recordID string, ids []string) (map[string][]workitembiz.RecordCommentReaction, error) {
	// Rank active readers before limiting the preview so the caller's flag covers all rows.
	rows, err := access.tx.QueryContext(ctx, `WITH ranked AS (
		SELECT reaction.comment_id,reaction.reaction_key,reaction.member_id,
			row_number() OVER (PARTITION BY reaction.comment_id,reaction.reaction_key
				ORDER BY reaction.created_at,reaction.member_id COLLATE "C") AS ordinal
		FROM record_comment_reactions reaction
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(reaction.tenant_id,reaction.project_id,reaction.record_id)
		JOIN project_members membership ON (membership.tenant_id,membership.project_id,membership.member_id)=
			(reaction.tenant_id,reaction.project_id,reaction.member_id)
		JOIN tenant_members member ON (member.tenant_id,member.id)=(reaction.tenant_id,reaction.member_id)
		LEFT JOIN users account ON account.id=member.user_id
		WHERE (reaction.tenant_id,reaction.project_id,reaction.record_id)=($1,$2,$3) AND reaction.comment_id=ANY($4::uuid[])
			AND member.status='active' AND (member.user_id IS NULL OR account.status='active')
			AND (`+authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("reaction.member_id"), authzsql.Ref("membership.role='admin'"), authzsql.NotDeleted)+`)
	)
	SELECT comment_id::text,reaction_key,count(*),bool_or(member_id=$5),
		jsonb_agg(member_id ORDER BY ordinal) FILTER (WHERE ordinal<=$6)
	FROM ranked GROUP BY comment_id,reaction_key ORDER BY comment_id,reaction_key COLLATE "C"`,
		access.actor.TenantID(), access.projectID, recordID, ids, access.actor.MemberID(), workitemmodel.MaxCommentReactionMembers)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	result := make(map[string][]workitembiz.RecordCommentReaction, len(ids))
	for rows.Next() {
		var id string
		var reaction workitembiz.RecordCommentReaction
		var members []byte
		if err := rows.Scan(&id, &reaction.Key, &reaction.Count, &reaction.ReactedByMe, &members); err != nil {
			return nil, err
		}
		if err := json.Unmarshal(members, &reaction.MemberIDs); err != nil {
			return nil, err
		}
		result[id] = append(result[id], reaction)
	}
	return result, rows.Err()
}
