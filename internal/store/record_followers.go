package store

import (
	"context"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"ones.local/backend/internal/authz"

	"ones.local/backend/internal/authzsql"
)

type RecordFollower struct {
	MemberID   string    `json:"memberId"`
	Name       string    `json:"name"`
	FollowedAt time.Time `json:"followedAt"`
}

type RecordFollowerPage struct {
	Items      []RecordFollower `json:"items"`
	NextCursor string           `json:"nextCursor,omitempty"`
}

type FollowedRecordQuery struct {
	RecordPageQuery
	ProjectID string `json:"projectId,omitempty"`
}

type FollowedRecord struct {
	ProjectID   string     `json:"projectId"`
	ProjectName string     `json:"projectName"`
	RecordID    string     `json:"recordId"`
	Title       string     `json:"title"`
	TypeID      string     `json:"typeId"`
	TypeName    string     `json:"typeName"`
	Status      string     `json:"status"`
	DisplayCode string     `json:"displayCode,omitempty"`
	FollowedAt  time.Time  `json:"followedAt"`
	ArchivedAt  *time.Time `json:"archivedAt,omitempty"`
}

type FollowedRecordPage struct {
	Items      []FollowedRecord `json:"items"`
	NextCursor string           `json:"nextCursor,omitempty"`
}

func (s *Store) SetRecordFollower(ctx context.Context, actor Principal, projectID, recordID, memberID string, following bool) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if memberID == "" {
		memberID = actor.MemberID
	}
	if !configIdentifier.MatchString(memberID) {
		return invalid("invalid_follower_member", "请提供有效的关注人")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	scope, err := recordAuthorizationContext(tx, actor, projectID, "follower.write")
	if err != nil {
		return err
	}
	if err := lockTenantDirectory(ctx, scope.Transaction(), actor.TenantID, false); err != nil {
		return err
	}
	// Following is a personal action available to viewers. Take the normal
	// project write lock without requiring a role that edits work items.
	_, _, role, err := projectRoleAccess(ctx, scope.Transaction(), actor, scope.ProjectID(), true)
	if err != nil {
		return err
	}
	access := newRecordAccess(tx, actor, projectID)
	access.admin, access.writing = role == "admin", true
	if memberID != actor.MemberID && !access.admin {
		return &Error{Status: 403, Code: "project_admin_required", Message: "需要项目管理员权限"}
	}
	if err := access.requireVisible(ctx, recordID); err != nil {
		return err
	}
	if following && memberID != actor.MemberID {
		if err := requireRecordFollowerTarget(ctx, tx, actor.TenantID, projectID, recordID, memberID); err != nil {
			return err
		}
	}
	if err := writeRecordFollower(ctx, tx, actor, projectID, recordID, memberID, following); err != nil {
		return err
	}
	return tx.Commit()
}

func requireRecordFollowerTarget(ctx context.Context, tx *sql.Tx, tenantID, projectID, recordID, memberID string) error {
	// The project and tenant directory locks were acquired by the caller.
	// The actor's admin view must never substitute for the follower's ACL.
	target := Principal{TenantID: tenantID, MemberID: memberID}
	access, err := loadRecordWriteAccess(ctx, tx, target, projectID)
	if err == nil {
		err = requireTenantMember(ctx, tx, target)
	}
	if err == nil {
		err = access.requireVisible(ctx, recordID)
	}
	var problem *Error
	if errors.As(err, &problem) {
		return missing("record_follower_member_not_found", "关注人不存在或无法读取此工作项")
	}
	return err
}

func writeRecordFollower(ctx context.Context, tx *sql.Tx, actor Principal, projectID, recordID, memberID string, following bool) error {
	query := `DELETE FROM record_followers WHERE (tenant_id,project_id,record_id,member_id)=($1,$2,$3,$4)`
	eventType := recordUnfollowedEvent
	if following {
		query = `INSERT INTO record_followers (tenant_id,project_id,record_id,member_id)
			VALUES ($1,$2,$3,$4) ON CONFLICT (tenant_id,project_id,record_id,member_id) DO NOTHING`
		eventType = recordFollowedEvent
	}
	result, err := tx.ExecContext(ctx, query, actor.TenantID, projectID, recordID, memberID)
	if err != nil {
		return err
	}
	rows, err := result.RowsAffected()
	if err != nil || rows == 0 {
		return err
	}
	record := Record{ID: recordID}
	if err := tx.QueryRowContext(ctx, `SELECT revision FROM records WHERE (tenant_id,project_id,id)=($1,$2,$3)`,
		actor.TenantID, projectID, recordID).Scan(&record.Revision); err != nil {
		return err
	}
	return appendEvent(ctx, tx, actor, projectID, eventType, recordResource(record), map[string]any{"memberId": memberID})
}

func (s *Store) RecordFollowers(ctx context.Context, actor Principal, projectID, recordID string,
	query RecordPageQuery,
) (RecordFollowerPage, error) {
	if actor.IsApplication() {
		return RecordFollowerPage{}, applicationOperationForbidden()
	}
	limit, err := recordPageLimit(query.Limit)
	if err != nil {
		return RecordFollowerPage{}, err
	}
	after, err := recordFollowerPosition(query.Cursor)
	if err != nil {
		return RecordFollowerPage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return RecordFollowerPage{}, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return RecordFollowerPage{}, err
	}
	access, _, err := authorizeRecordResourceRead(ctx, tx, actor, projectID, "follower.read")
	if err != nil {
		return RecordFollowerPage{}, err
	}
	if err := access.requireVisible(ctx, recordID); err != nil {
		return RecordFollowerPage{}, err
	}
	items, err := queryRows(ctx, tx, scanRecordFollower, `SELECT follower.member_id, COALESCE(m.name,u.nickname,u.name,m.id), follower.created_at
		FROM record_followers follower
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(follower.tenant_id,follower.project_id,follower.record_id)
		JOIN project_members membership ON (membership.tenant_id,membership.project_id,membership.member_id)=
			(follower.tenant_id,follower.project_id,follower.member_id)
		JOIN tenant_members m ON (m.tenant_id,m.id)=(follower.tenant_id,follower.member_id)
		LEFT JOIN users u ON u.id=m.user_id
		WHERE (follower.tenant_id,follower.project_id,follower.record_id)=($1,$2,$3)
			AND follower.member_id>$4 AND m.disabled_at IS NULL AND (m.user_id IS NULL OR u.status='active')
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("follower.member_id"), authzsql.Ref("membership.role='admin'"), authzsql.NotDeleted)+`
		ORDER BY follower.member_id LIMIT $5`, actor.TenantID, projectID, recordID, after, limit+1)
	if err != nil {
		return RecordFollowerPage{}, err
	}
	page := RecordFollowerPage{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		page.NextCursor = base64.RawURLEncoding.EncodeToString([]byte(items[limit-1].MemberID))
	}
	return page, tx.Commit()
}

func scanRecordFollower(row scanner) (RecordFollower, error) {
	var follower RecordFollower
	err := row.Scan(&follower.MemberID, &follower.Name, &follower.FollowedAt)
	follower.FollowedAt = follower.FollowedAt.UTC()
	return follower, err
}

func recordFollowerPosition(cursor string) (string, error) {
	if cursor == "" {
		return "", nil
	}
	if len(cursor) > 256 {
		return "", invalid("invalid_cursor", "关注人列表分页标识无效")
	}
	value, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil || !configIdentifier.Match(value) {
		return "", invalid("invalid_cursor", "关注人列表分页标识无效")
	}
	return string(value), nil
}

func (s *Store) FollowedRecords(ctx context.Context, actor Principal, query FollowedRecordQuery) (FollowedRecordPage, error) {
	if actor.IsApplication() {
		return FollowedRecordPage{}, applicationOperationForbidden()
	}
	if query.ProjectID != "" && !configIdentifier.MatchString(query.ProjectID) {
		return FollowedRecordPage{}, invalid("invalid_project_id", "项目标识无效")
	}
	limit, err := recordPageLimit(query.Limit)
	if err != nil {
		return FollowedRecordPage{}, err
	}
	projectID, recordID, err := myWorkPosition(query.Cursor)
	if err != nil || (projectID != "" && query.ProjectID != "" && query.ProjectID != projectID) {
		return FollowedRecordPage{}, invalid("invalid_cursor", "关注的工作项列表分页标识无效")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return FollowedRecordPage{}, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return FollowedRecordPage{}, err
	}
	subject, err := actor.AuthorizationSubject()
	if err != nil {
		return FollowedRecordPage{}, err
	}
	scope, err := authz.NewTenantContext(tx, subject, actor.TenantID, "follower.list_personal")
	if err != nil {
		return FollowedRecordPage{}, err
	}
	items, err := queryRows(ctx, scope.Transaction(), scanFollowedRecord, `SELECT p.id,p.name,r.id,r.title,kind.id,kind.name,r.status,
		`+recordDisplayCodeSQL+`,follower.created_at,r.archived_at
		FROM record_followers follower
		JOIN records r ON (r.tenant_id,r.project_id,r.id)=(follower.tenant_id,follower.project_id,follower.record_id)
		JOIN active_projects p ON (p.tenant_id,p.id)=(r.tenant_id,r.project_id)
		JOIN project_members membership ON (membership.tenant_id,membership.project_id,membership.member_id)=
			(follower.tenant_id,follower.project_id,follower.member_id)
		JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
		WHERE (follower.tenant_id,follower.member_id)=($1,$2)
			AND ($3='' OR follower.project_id=$3)
			AND ($5::uuid IS NULL OR (follower.project_id,follower.record_id)>($4,$5::uuid))
			AND `+authzsql.RowVisible(authzsql.Table("r"), authzsql.Param(2), authzsql.Ref("membership.role='admin'"), authzsql.NotDeleted)+`
		ORDER BY follower.project_id,follower.record_id LIMIT $6`, scope.TenantID(), scope.Subject().MemberID(), query.ProjectID, projectID,
		sql.NullString{String: recordID, Valid: recordID != ""}, limit+1)
	if err != nil {
		return FollowedRecordPage{}, err
	}
	page := FollowedRecordPage{Items: items}
	if len(items) > limit {
		page.Items = items[:limit]
		last := items[limit-1]
		raw, err := json.Marshal([2]string{last.ProjectID, last.RecordID})
		if err != nil {
			return FollowedRecordPage{}, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	return page, tx.Commit()
}

func scanFollowedRecord(row scanner) (FollowedRecord, error) {
	var item FollowedRecord
	err := row.Scan(&item.ProjectID, &item.ProjectName, &item.RecordID, &item.Title, &item.TypeID, &item.TypeName,
		&item.Status, &item.DisplayCode, &item.FollowedAt, &item.ArchivedAt)
	item.FollowedAt = item.FollowedAt.UTC()
	if item.ArchivedAt != nil {
		archived := item.ArchivedAt.UTC()
		item.ArchivedAt = &archived
	}
	return item, err
}
