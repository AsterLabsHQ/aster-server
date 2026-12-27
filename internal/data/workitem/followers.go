package workitem

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	workitembiz "github.com/AsterLabsHQ/aster-server/internal/biz/workitem"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	"github.com/AsterLabsHQ/aster-server/internal/data/statussql"
)

// SetRecordFollower adds or removes a follower on recordID.
func (s *Service) SetRecordFollower(ctx context.Context, actor workitembiz.Actor, projectID, recordID, memberID string, following bool) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if memberID == "" {
		memberID = actor.MemberID()
	}
	if !workitembiz.ConfigIdentifier.MatchString(memberID) {
		return invalid("invalid_follower_member", "请提供有效的关注人")
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		scope, err := recordAuthorizationContext(tx, actor, projectID, "follower.write")
		if err != nil {
			return err
		}
		if err := lockTenantDirectory(ctx, scope.Transaction(), actor.TenantID(), false); err != nil {
			return err
		}
		memberIDs := []string{actor.MemberID()}
		if following && memberID != actor.MemberID() {
			// Verify authority before touching another member's identity.
			_, role, err := projectRoleAccess(ctx, tx, actor, projectID, false)
			if err != nil {
				return err
			}
			if role != "admin" {
				return forbidden("project_admin_required", "需要项目管理员权限")
			}
			memberIDs = append(memberIDs, memberID)
		}
		if err := authzread.ShareMemberIdentities(ctx, tx, actor.TenantID(), memberIDs...); err != nil {
			return err
		}
		// Following is a personal action available to viewers.
		_, role, err := authzread.ShareProjectRoleAccess(ctx, scope.Transaction(), actor.Subject, scope.ProjectID())
		if err != nil {
			return err
		}
		access := newRecordAccess(tx, actor, projectID)
		access.admin, access.writing = role == "admin", true
		if memberID != actor.MemberID() && !access.admin {
			return forbidden("project_admin_required", "需要项目管理员权限")
		}
		if err := access.lockOrdinaryRecordWrite(ctx, recordID); err != nil {
			return err
		}
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		if following && memberID != actor.MemberID() {
			if err := requireRecordFollowerTarget(ctx, tx, actor.TenantID(), projectID, recordID, memberID); err != nil {
				return err
			}
		}
		return s.writeRecordFollower(ctx, tx, actor, projectID, recordID, memberID, following)
	})
}

func requireRecordFollowerTarget(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, memberID string) error {
	// The project and tenant directory locks were acquired by the caller.
	// The actor's admin view must never substitute for the follower's ACL.
	subject, err := authz.NewMemberSubject(tenantID, memberID)
	if err != nil {
		return missing("record_follower_member_not_found", "关注人不存在或无法读取此工作项")
	}
	target := workitembiz.Actor{Subject: subject}
	_, role, err := authzread.ShareProjectParticipantRoleAccess(ctx, tx, target.Subject, projectID)
	if err == nil {
		access := newRecordAccess(tx, target, projectID)
		access.admin, access.writing = role == "admin", true
		err = access.requireVisible(ctx, recordID)
	}
	var problem *errs.Error
	if errors.As(err, &problem) {
		return missing("record_follower_member_not_found", "关注人不存在或无法读取此工作项")
	}
	return err
}

func (s *Service) writeRecordFollower(ctx context.Context, tx *sql.Tx, actor workitembiz.Actor, projectID, recordID, memberID string, following bool) error {
	var result sql.Result
	var err error
	eventType := eventmodel.RecordUnfollowedEvent
	if following {
		eventType = eventmodel.RecordFollowedEvent
		result, err = tx.ExecContext(ctx, `INSERT INTO record_followers (tenant_id,project_id,record_id,member_id)
			VALUES ($1,$2,$3,$4) ON CONFLICT (tenant_id,project_id,record_id,member_id) DO NOTHING`,
			actor.TenantID(), projectID, recordID, memberID)
	} else {
		result, err = tx.ExecContext(ctx, `DELETE FROM record_followers WHERE (tenant_id,project_id,record_id,member_id)=($1,$2,$3,$4)`,
			actor.TenantID(), projectID, recordID, memberID)
	}
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil || rows == 0 {
		return err
	}
	var revision int64
	if err := tx.QueryRowContext(ctx, `SELECT revision FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		actor.TenantID(), projectID, recordID).Scan(&revision); err != nil {
		return err
	}
	resource := ProjectEventResource{Type: "work_item", ID: recordID, Revision: revision}
	return s.appendProjectEvent(ctx, tx, actor, projectID, eventType, resource, map[string]any{"memberId": memberID})
}

// RecordFollowers returns one cursor-paginated page of active followers who can still read recordID.
func (s *Service) RecordFollowers(ctx context.Context, actor workitembiz.Actor, projectID, recordID string,
	query workitembiz.RecordPageQuery,
) (workitembiz.RecordFollowerPage, error) {
	if actor.IsApplication() {
		return workitembiz.RecordFollowerPage{}, applicationOperationForbidden()
	}
	limit, err := recordPageLimit(query.Limit)
	if err != nil {
		return workitembiz.RecordFollowerPage{}, err
	}
	after, err := recordFollowerPosition(query.Cursor)
	if err != nil {
		return workitembiz.RecordFollowerPage{}, err
	}
	var page workitembiz.RecordFollowerPage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return err
		}
		access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "follower.read")
		if err != nil {
			return err
		}
		if err := access.requireVisible(ctx, recordID); err != nil {
			return err
		}
		rows, err := tx.QueryContext(ctx, `SELECT follower.member_id, COALESCE(m.name,u.nickname,u.name,m.id), follower.created_at
			FROM record_followers follower
			JOIN records r ON (r.tenant_id,r.project_id,r.id)=(follower.tenant_id,follower.project_id,follower.record_id)
			JOIN project_members membership ON (membership.tenant_id,membership.project_id,membership.member_id)=
				(follower.tenant_id,follower.project_id,follower.member_id)
			JOIN tenant_members m ON (m.tenant_id,m.id)=(follower.tenant_id,follower.member_id)
			LEFT JOIN users u ON u.id=m.user_id
			WHERE (follower.tenant_id,follower.project_id,follower.record_id)=($1,$2,$3)
				AND follower.member_id>$4 AND m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status='active')
				AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("follower.member_id"), authzsql.Ref("membership.role='admin'"), authzsql.NotDeleted)+`
			ORDER BY follower.member_id LIMIT $5`, actor.TenantID(), projectID, recordID, after, limit+1)
		items, err := scanRows(rows, err, scanRecordFollower)
		if err != nil {
			return err
		}
		page = workitembiz.RecordFollowerPage{Items: items}
		if len(items) > limit {
			page.Items = items[:limit]
			page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(items[limit-1].MemberID))
		}
		return nil
	})
	if err != nil {
		return workitembiz.RecordFollowerPage{}, err
	}
	return page, nil
}

func scanRecordFollower(row scanner) (workitembiz.RecordFollower, error) {
	var follower workitembiz.RecordFollower
	err := row.Scan(&follower.MemberID, &follower.Name, &follower.FollowedAt)
	follower.FollowedAt = follower.FollowedAt.UTC()
	return follower, err
}

// loadRecordFollowSummary computes the caller's follow state and visible follower
// count using the exact same active-member and row-visibility rules as RecordFollowers.
func loadRecordFollowSummary(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, memberID string) (bool, int64, error) {
	var followed bool
	var count int64
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(bool_or(follower.member_id = $4), false), count(*)
		FROM record_followers follower
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(follower.tenant_id,follower.project_id,follower.record_id)
		JOIN project_members membership ON (membership.tenant_id,membership.project_id,membership.member_id)=
			(follower.tenant_id,follower.project_id,follower.member_id)
		JOIN tenant_members m ON (m.tenant_id,m.id)=(follower.tenant_id,follower.member_id)
		LEFT JOIN users u ON u.id=m.user_id
		WHERE (follower.tenant_id,follower.project_id,follower.record_id)=($1,$2,$3)
			AND m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status='active')
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("follower.member_id"), authzsql.Ref("membership.role='admin'"), authzsql.NotDeleted),
		tenantID, projectID, recordID, memberID).Scan(&followed, &count)
	return followed, count, err
}

func recordFollowerPosition(cursor string) (string, error) {
	if cursor == "" {
		return "", nil
	}
	if len(cursor) > 256 {
		return "", invalid("invalid_cursor", "关注人列表分页标识无效")
	}
	value, err := base64.RawURLEncoding.Strict().DecodeString(cursor)
	if err != nil || base64.RawURLEncoding.EncodeToString(value) != cursor || !workitembiz.ConfigIdentifier.Match(value) {
		return "", invalid("invalid_cursor", "关注人列表分页标识无效")
	}
	return string(value), nil
}

// FollowedRecords returns one cursor-paginated page of work items followed by actor.
func (s *Service) FollowedRecords(ctx context.Context, actor workitembiz.Actor, query workitembiz.FollowedRecordQuery) (workitembiz.FollowedRecordPage, error) {
	if actor.IsApplication() {
		return workitembiz.FollowedRecordPage{}, applicationOperationForbidden()
	}
	if query.ProjectID != "" && !workitembiz.ConfigIdentifier.MatchString(query.ProjectID) {
		return workitembiz.FollowedRecordPage{}, invalid("invalid_project_id", "项目标识无效")
	}
	limit, err := recordPageLimit(query.Limit)
	if err != nil {
		return workitembiz.FollowedRecordPage{}, err
	}
	projectID, recordID, err := myWorkPosition(query.Cursor)
	if err != nil || (projectID != "" && query.ProjectID != "" && query.ProjectID != projectID) {
		return workitembiz.FollowedRecordPage{}, invalid("invalid_cursor", "关注的工作项列表分页标识无效")
	}
	var page workitembiz.FollowedRecordPage
	err = s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return err
		}
		scope, err := authz.NewTenantContext(tx, actor.Subject, actor.TenantID(), "follower.list_personal")
		if err != nil {
			return err
		}
		rows, err := scope.Transaction().QueryContext(ctx, `SELECT p.id,p.name,p.space_id,r.id,r.title,kind.id,kind.name,r.status,
			COALESCE(status.definition->>'name',''),COALESCE(status.definition->>'category',''),`+statussql.Color+`,
			`+recordDisplayCodeSQL+`,follower.created_at,r.archived_at
			FROM record_followers follower
			JOIN records r ON (r.tenant_id,r.project_id,r.id)=(follower.tenant_id,follower.project_id,follower.record_id)
			JOIN active_projects p ON (p.tenant_id,p.id)=(r.tenant_id,r.project_id)
			JOIN project_members membership ON (membership.tenant_id,membership.project_id,membership.member_id)=
				(follower.tenant_id,follower.project_id,follower.member_id)
			JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
			LEFT JOIN project_record_flows flow ON (flow.tenant_id,flow.project_id,flow.config_revision,flow.type_id,flow.flow_key)
				=(r.tenant_id,r.project_id,r.flow_config_revision,r.type_id,r.flow_key)
			LEFT JOIN LATERAL (
				SELECT definition FROM jsonb_array_elements(flow.snapshot->'statuses') AS definition WHERE definition->>'id'=r.status LIMIT 1
			) status ON true
			WHERE (follower.tenant_id,follower.member_id)=($1,$2)
				AND ($3='' OR follower.project_id=$3)
				AND ($5::uuid IS NULL OR (follower.project_id,follower.record_id)>($4,$5::uuid))
				AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("membership.role='admin'"), authzsql.NotDeleted)+`
			ORDER BY follower.project_id,follower.record_id LIMIT $6`, scope.TenantID(), scope.Subject().MemberID(), query.ProjectID, projectID,
			sql.NullString{String: recordID, Valid: recordID != ""}, limit+1)
		items, err := scanRows(rows, err, scanFollowedRecord)
		if err != nil {
			return err
		}
		page = workitembiz.FollowedRecordPage{Items: items}
		if len(items) > limit {
			page.Items = items[:limit]
			last := items[limit-1]
			raw, err := json.Marshal([2]string{last.ProjectID, last.RecordID})
			if err != nil {
				return err
			}
			page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		return nil
	})
	if err != nil {
		return workitembiz.FollowedRecordPage{}, err
	}
	return page, nil
}

func scanFollowedRecord(row scanner) (workitembiz.FollowedRecord, error) {
	var item workitembiz.FollowedRecord
	err := row.Scan(&item.ProjectID, &item.ProjectName, &item.SpaceID, &item.RecordID, &item.Title, &item.TypeID, &item.TypeName,
		&item.Status, &item.StatusName, &item.StatusCategory, &item.StatusColor, &item.DisplayCode, &item.FollowedAt, &item.ArchivedAt)
	item.FollowedAt = item.FollowedAt.UTC()
	if item.ArchivedAt != nil {
		archived := item.ArchivedAt.UTC()
		item.ArchivedAt = &archived
	}
	return item, err
}
