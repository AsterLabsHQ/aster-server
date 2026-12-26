package notification

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	eventmodel "github.com/AsterLabsHQ/aster-server/internal/biz/event"
	notificationbiz "github.com/AsterLabsHQ/aster-server/internal/biz/notification"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	"github.com/AsterLabsHQ/aster-server/internal/biz/validate"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzsql"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

var validInboxIdentifier = validate.ConfigIdentifierPattern

const maxNotificationReadSnapshots = 100

const memberNotificationColumns = `notification.id, notification.kind, COALESCE(access.space_id,''),
	COALESCE(access.request_id,project_access.request_id,''),
	COALESCE(request.status, project_access.status, CASE WHEN record_import.notification_id IS NOT NULL THEN import_session.status END, ''), COALESCE(notification_project.id,''),
	COALESCE(r.id::text,''), COALESCE(followed.event_type,personal.event_type,CASE
		WHEN mention.notification_id IS NOT NULL THEN '` + eventmodel.RecordCommentMentionedEvent + `'
		WHEN review_issue.notification_id IS NOT NULL THEN '` + eventmodel.RecordReviewIssueRaisedEvent + `'
		WHEN record_import.notification_id IS NOT NULL THEN '` + eventmodel.RecordImportCompletedEvent + `' END,''),
	COALESCE((notification.kind='space_access_review' AND request.status='pending')
		OR (notification.kind='project_access_review' AND project_access.status='pending'),false),
	notification.created_at, notification.latest_at, notification.merge_count, notification.read_at,
	COALESCE(notified_comment.id::text,''), COALESCE(CASE WHEN notified_comment.id IS NOT NULL OR review_issue.notification_id IS NOT NULL OR agent.id IS NOT NULL THEN r.title END,''),
	CASE WHEN notified_comment.id IS NOT NULL OR review_issue.notification_id IS NOT NULL OR agent.id IS NOT NULL THEN ` + recordDisplayCodeSQL + ` ELSE '' END, r.archived_at IS NOT NULL,
	COALESCE(CASE WHEN digest.notification_id IS NOT NULL THEN rule_revision.name END,''),
	COALESCE(record_import.import_id::text,''),
	COALESCE(CASE WHEN record_import.notification_id IS NOT NULL THEN import_session.mode END,''),
	COALESCE(CASE WHEN record_import.notification_id IS NOT NULL THEN import_session.file_name END,''),
	COALESCE(CASE WHEN record_import.notification_id IS NOT NULL THEN import_session.total_rows END,0),
	COALESCE(CASE WHEN record_import.notification_id IS NOT NULL THEN import_session.created_rows END,0),
	COALESCE(CASE WHEN record_import.notification_id IS NOT NULL THEN import_session.updated_rows END,0),
	COALESCE(CASE WHEN record_import.notification_id IS NOT NULL THEN import_session.unchanged_rows END,0),
	COALESCE(CASE WHEN record_import.notification_id IS NOT NULL THEN import_session.failed_rows END,0),
	COALESCE(CASE WHEN record_import.notification_id IS NOT NULL THEN import_session.skipped_rows END,0),
	COALESCE(agent.id::text,''), COALESCE(agent_notice.activity_seq,0)`

const memberNotificationFrom = ` FROM member_notifications notification
	LEFT JOIN member_space_access_notifications access
		ON (access.tenant_id,access.notification_id,access.recipient_member_id,access.kind)=
			(notification.tenant_id,notification.id,notification.recipient_member_id,notification.kind)
	LEFT JOIN space_access_requests request
		ON (request.tenant_id,request.space_id,request.id)=(access.tenant_id,access.space_id,access.request_id)
	LEFT JOIN member_project_access_notifications project_access
		ON (project_access.tenant_id,project_access.notification_id,project_access.recipient_member_id,project_access.kind)=
			(notification.tenant_id,notification.id,notification.recipient_member_id,notification.kind)
	LEFT JOIN member_automation_notifications automation
		ON (automation.tenant_id,automation.notification_id,automation.recipient_member_id,automation.kind)=
			(notification.tenant_id,notification.id,notification.recipient_member_id,notification.kind)
		AND automation.run_id=notification.latest_source_id
	LEFT JOIN member_metric_digest_notifications digest
		ON (digest.tenant_id,digest.notification_id,digest.recipient_member_id,digest.kind)=
			(notification.tenant_id,notification.id,notification.recipient_member_id,notification.kind)
	LEFT JOIN member_record_import_notifications record_import
		ON (record_import.tenant_id,record_import.notification_id,record_import.recipient_member_id,record_import.kind)=
			(notification.tenant_id,notification.id,notification.recipient_member_id,notification.kind)
	LEFT JOIN record_import_sessions import_session
		ON (import_session.tenant_id,import_session.project_id,import_session.id)=
			(record_import.tenant_id,record_import.project_id,record_import.import_id)
	LEFT JOIN automation_runs run
		ON (run.tenant_id,run.project_id,run.id)=(notification.tenant_id,
			COALESCE(automation.project_id,digest.project_id),COALESCE(automation.run_id,digest.run_id))
	LEFT JOIN automation_rule_revisions rule_revision
		ON (rule_revision.tenant_id,rule_revision.project_id,rule_revision.rule_id,rule_revision.revision)=
			(run.tenant_id,run.project_id,run.rule_id,run.rule_revision)
	LEFT JOIN member_follower_notifications followed
		ON (followed.tenant_id,followed.notification_id,followed.recipient_member_id,followed.kind)=
			(notification.tenant_id,notification.id,notification.recipient_member_id,notification.kind)
		AND (followed.event_id=notification.latest_source_id OR notification.kind='comment_reply')
	LEFT JOIN member_comment_mention_notifications mention
		ON (mention.tenant_id,mention.notification_id,mention.recipient_member_id,mention.kind)=
			(notification.tenant_id,notification.id,notification.recipient_member_id,notification.kind)
	LEFT JOIN member_review_issue_notifications review_issue
		ON (review_issue.tenant_id,review_issue.notification_id,review_issue.recipient_member_id,review_issue.kind)=
			(notification.tenant_id,notification.id,notification.recipient_member_id,notification.kind)
	LEFT JOIN record_comments notified_comment
		ON notification.kind IN ('comment_mention','comment_reply') AND notified_comment.deleted_at IS NULL
			AND (notified_comment.tenant_id,notified_comment.project_id,notified_comment.record_id,notified_comment.id)=
				(notification.tenant_id,COALESCE(mention.project_id,followed.project_id),
					COALESCE(mention.record_id,followed.record_id),COALESCE(mention.comment_id,followed.comment_id))
	LEFT JOIN member_agent_notifications agent_notice
		ON (agent_notice.tenant_id,agent_notice.notification_id,agent_notice.recipient_member_id,agent_notice.kind)=
			(notification.tenant_id,notification.id,notification.recipient_member_id,notification.kind)
	LEFT JOIN agent_runs agent
		ON (agent.tenant_id,agent.project_id,agent.id,agent.triggered_by)=
			(agent_notice.tenant_id,agent_notice.project_id,agent_notice.run_id,agent_notice.recipient_member_id)
	LEFT JOIN member_personal_notifications personal
		ON (personal.tenant_id,personal.notification_id,personal.recipient_member_id,personal.kind)=
			(notification.tenant_id,notification.id,notification.recipient_member_id,notification.kind)
		AND personal.source_id=notification.latest_source_id
	LEFT JOIN records r
		ON (r.tenant_id,r.project_id,r.id)=(notification.tenant_id,
			COALESCE(run.project_id,followed.project_id,mention.project_id,review_issue.project_id,agent.project_id,personal.project_id),
			COALESCE(run.source_record_id,followed.record_id,mention.record_id,review_issue.issue_record_id,agent.record_id,personal.record_id))
	LEFT JOIN active_projects notification_project
		ON (notification_project.tenant_id,notification_project.id)=
			(notification.tenant_id,COALESCE(r.project_id,digest.project_id,record_import.project_id,project_access.project_id))
	LEFT JOIN project_members recipient
		ON (recipient.tenant_id,recipient.project_id,recipient.member_id)=(notification_project.tenant_id,notification_project.id,notification.recipient_member_id)`

// The typed row establishes the original recipient. Review access also uses
// the same active configuration and effective membership as request review.
// Rejected applicants can see their results without joining the project.
// Work item notifications apply the current recipient's project and record ACL.
const memberNotificationVisibilityStart = `(notification.tenant_id,notification.recipient_member_id)=($1,$2)
	AND (access.space_id IS NULL OR EXISTS (SELECT 1 FROM active_spaces space
		WHERE (space.tenant_id,space.id)=(access.tenant_id,access.space_id)))
	AND ((notification.kind='space_access_result' AND request.applicant_member_id=notification.recipient_member_id)
		OR notification.kind='` + notificationmodel.NodeConsentRevokedKind + `'
		OR (notification.kind='space_access_review' AND EXISTS (
			SELECT 1 FROM space_access_policy_approvers approver
			JOIN space_effective_members member ON (member.tenant_id,member.space_id,member.member_id)=
				(approver.tenant_id,approver.space_id,approver.member_id)
			WHERE (approver.tenant_id,approver.space_id,approver.member_id)=
				(access.tenant_id,access.space_id,notification.recipient_member_id)))
		OR (project_access.notification_id IS NOT NULL AND notification_project.id IS NOT NULL
			AND EXISTS (SELECT 1 FROM tenant_members m JOIN users u ON u.id=m.user_id
				WHERE (m.tenant_id,m.id)=($1,$2) AND m.kind='human' AND m.status='active' AND u.status='active')
			AND ((notification.kind='project_access_result' AND project_access.applicant_member_id=$2
					AND (recipient.member_id IS NOT NULL OR notification_project.space_id IN (
						SELECT space_id FROM space_effective_members WHERE (tenant_id,member_id)=($1,$2))))
				OR (notification.kind='project_access_review' AND project_access.applicant_member_id<>$2
					AND (recipient.role='admin' OR notification_project.space_id IN (
						SELECT space_id FROM space_effective_members WHERE (tenant_id,member_id)=($1,$2) AND role='admin')))))
		OR (notification_project.id IS NOT NULL AND recipient.member_id IS NOT NULL AND (
			(notification.kind='metric_digest' AND run.status='succeeded')
			OR (notification.kind='record_import_completed' AND record_import.notification_id IS NOT NULL AND import_session.id IS NOT NULL)
			OR (((notification.kind='automation_work_item' AND run.status='succeeded' AND r.archived_at IS NULL)
				OR notification.kind='followed_work_item'
				OR (personal.notification_id IS NOT NULL AND notification.kind IN ('work_item_assigned','work_item_node_assigned','work_item_due'))
				OR (agent.id IS NOT NULL AND EXISTS (
					SELECT FROM tenant_members m JOIN users u ON u.id=m.user_id
					WHERE (m.tenant_id,m.id)=(agent.tenant_id,agent.triggered_by)
						AND m.kind='human' AND m.status='active' AND u.status='active'))
				OR notified_comment.id IS NOT NULL
				OR (notification.kind='review_issue' AND review_issue.notification_id IS NOT NULL))
				AND `

const memberNotificationVisibilityDeleted = `)
			OR (notification.kind='followed_work_item' AND followed.event_type='work_item.deleted'
				AND `

func scanMemberNotification(row platformdb.RowScanner) (notificationbiz.MemberNotification, error) {
	var item notificationbiz.MemberNotification
	var readAt sql.NullTime
	var commentID, digestTitle, importMode, importFileName string
	workItem := &notificationbiz.NotificationWorkItem{}
	var importTotal, importCreated, importUpdated, importUnchanged, importFailed, importSkipped int
	var archived bool
	err := row.Scan(&item.ID, &item.Kind, &item.SpaceID, &item.RequestID, &item.Status, &item.ProjectID,
		&item.RecordID, &item.EventType, &item.Actionable, &item.CreatedAt, &item.LatestAt, &item.MergeCount, &readAt,
		&commentID, &workItem.Title, &workItem.DisplayCode, &archived, &digestTitle,
		&item.ImportID, &importMode, &importFileName, &importTotal, &importCreated, &importUpdated, &importUnchanged, &importFailed, &importSkipped,
		&item.RunID, &item.ActivitySeq)
	if err == nil {
		item.CreatedAt = item.CreatedAt.UTC()
		item.LatestAt = item.LatestAt.UTC()
		if readAt.Valid {
			when := readAt.Time.UTC()
			item.ReadAt = &when
		}
		if item.Kind == notificationmodel.CommentMentionKind || item.Kind == notificationmodel.CommentReplyKind {
			item.Content = notificationmodel.CommentNotificationContent(item.Kind, item.ProjectID, item.RecordID, commentID, workItem, archived)
		}
		if item.Kind == reviewIssueNotificationKind {
			item.Content = reviewIssueNotificationContent(item.ProjectID, item.RecordID, workItem, archived)
		}
		if item.Kind == metricDigestNotificationKind {
			item.Content = &notificationbiz.NotificationContent{Title: digestTitle, DigestURL: memberMetricDigestURL(item.ID)}
		}
		if item.Kind == recordImportNotificationKind {
			item.Content = recordImportNotificationContent(item.ProjectID, item.ImportID, importMode, item.Status, importFileName,
				importTotal, importCreated, importUpdated, importUnchanged, importFailed, importSkipped)
		}
		if item.Kind == notificationmodel.NodeConsentRevokedKind {
			item.Content = &notificationbiz.NotificationContent{Title: nodeConsentRevokedTitle}
		}
		switch item.Kind {
		case notificationmodel.AgentQuestionKind:
			item.Content = &notificationbiz.NotificationContent{Title: "智能体有问题需要你回复", WorkItem: workItem}
		case notificationmodel.AgentCompletedKind:
			item.Content = &notificationbiz.NotificationContent{Title: "智能体执行完成", WorkItem: workItem}
		case notificationmodel.AgentFailedKind:
			item.Content = &notificationbiz.NotificationContent{Title: "智能体执行失败", WorkItem: workItem}
		}
	}
	return item, err
}

func (s *Service) MemberNotifications(ctx context.Context, actor authz.Subject,
	query notificationbiz.MemberNotificationQuery,
) (notificationbiz.MemberNotificationPage, error) {
	if actor.Kind() != authz.Member {
		return notificationbiz.MemberNotificationPage{}, errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	if err := validateMemberNotificationFilter(query.ProjectID, query.Kind); err != nil {
		return notificationbiz.MemberNotificationPage{}, err
	}
	limit, err := memberNotificationPageLimit(query.Limit)
	if err != nil {
		return notificationbiz.MemberNotificationPage{}, err
	}
	scope := memberNotificationCursorScope(actor, query)
	position, err := decodeMemberNotificationPosition(query.Cursor, scope)
	if err != nil {
		return notificationbiz.MemberNotificationPage{}, errs.Invalid("invalid_cursor", "成员通知的分页标识无效")
	}
	tx, err := s.tx.DB().BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return notificationbiz.MemberNotificationPage{}, err
	}
	defer tx.Rollback()
	authorization, err := s.collaborators.Inbox.Authorize(ctx, tx, actor, memberNotificationReadPermission)
	if err != nil {
		return notificationbiz.MemberNotificationPage{}, err
	}

	unreadCount, err := countUnreadMemberNotifications(ctx, authorization, query.ProjectID, query.Kind)
	if err != nil {
		return notificationbiz.MemberNotificationPage{}, err
	}
	visibility := memberNotificationVisibilityStart +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) +
		memberNotificationVisibilityDeleted +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.Deleted) + `))))`
	rows, err := authorization.Transaction().QueryContext(ctx, `SELECT `+memberNotificationColumns+
		memberNotificationFrom+` WHERE `+visibility+memberNotificationFilter+`
			AND (NOT $5::boolean OR notification.read_at IS NULL)
			AND ($6::timestamptz IS NULL OR (notification.latest_at,notification.id)<($6,$7))
		ORDER BY notification.latest_at DESC,notification.id DESC LIMIT $8`, authorization.TenantID(), authorization.Subject().MemberID(),
		query.ProjectID, query.Kind, query.UnreadOnly, position.At, position.ID, limit+1)
	if err != nil {
		return notificationbiz.MemberNotificationPage{}, err
	}
	items, err := platformdb.ScanRows(rows, scanMemberNotification)
	if err != nil {
		return notificationbiz.MemberNotificationPage{}, err
	}
	page := notificationbiz.MemberNotificationPage{Items: items, UnreadCount: unreadCount}
	if len(items) > limit {
		page.Items = items[:limit]
		last := page.Items[limit-1]
		raw, err := json.Marshal(memberNotificationPosition{Scope: scope, At: &last.LatestAt, ID: last.ID})
		if err != nil {
			return notificationbiz.MemberNotificationPage{}, err
		}
		page.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
	}
	if err := s.renderMemberNotifications(ctx, tx, actor, page.Items); err != nil {
		return notificationbiz.MemberNotificationPage{}, err
	}
	return page, tx.Commit()
}

func memberNotificationCursorScope(actor authz.Subject, query notificationbiz.MemberNotificationQuery) string {
	parts := []string{"member_notifications", actor.TenantID(), actor.MemberID(), query.ProjectID, query.Kind, strconv.FormatBool(query.UnreadOnly)}
	digest := sha256.Sum256([]byte(strings.Join(parts, "\x00")))
	return base64.RawURLEncoding.EncodeToString(digest[:])
}

func (s *Service) MarkMemberNotificationRead(ctx context.Context, actor authz.Subject,
	notificationID string, mergeCount int,
) (notificationbiz.MemberNotification, error) {
	if actor.Kind() != authz.Member {
		return notificationbiz.MemberNotification{}, errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	if !validInboxIdentifier.MatchString(notificationID) {
		return notificationbiz.MemberNotification{}, memberNotificationMissing()
	}
	if !validNotificationReadMergeCount(mergeCount) {
		return notificationbiz.MemberNotification{}, invalidNotificationReadSnapshot()
	}
	tx, err := s.tx.DB().BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return notificationbiz.MemberNotification{}, err
	}
	defer tx.Rollback()
	authorization, err := s.collaborators.Inbox.Authorize(ctx, tx, actor, memberNotificationAckPermission)
	if err != nil {
		return notificationbiz.MemberNotification{}, err
	}
	ids := []string{notificationID}
	scopes, err := lockMemberNotificationWrite(ctx, authorization, ids, "")
	if err != nil {
		return notificationbiz.MemberNotification{}, err
	}
	if _, err := markVisibleMemberNotificationsRead(ctx, authorization, ids, []int{mergeCount}, "", scopes); err != nil {
		return notificationbiz.MemberNotification{}, err
	}
	// Read again after any concurrent mark waits so a retry returns the
	// persisted first timestamp even when its own update matched no rows.
	visibility := memberNotificationVisibilityStart +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) +
		memberNotificationVisibilityDeleted +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.Deleted) + `))))`
	item, err := scanMemberNotification(authorization.Transaction().QueryRowContext(ctx, `SELECT `+memberNotificationColumns+
		memberNotificationFrom+` WHERE `+visibility+
		` AND notification.id=$3 AND `+memberNotificationScopeLocks,
		authorization.TenantID(), authorization.Subject().MemberID(), notificationID, scopes.projects, scopes.spaces))
	if errors.Is(err, sql.ErrNoRows) {
		return notificationbiz.MemberNotification{}, memberNotificationMissing()
	}
	if err != nil {
		return notificationbiz.MemberNotification{}, err
	}
	items := []notificationbiz.MemberNotification{item}
	if err := s.renderMemberNotifications(ctx, tx, actor, items); err != nil {
		return notificationbiz.MemberNotification{}, err
	}
	return items[0], tx.Commit()
}

func (s *Service) MarkMemberNotificationsRead(ctx context.Context, actor authz.Subject, projectID string,
	snapshots []notificationbiz.MemberNotificationReadSnapshot,
) (int64, error) {
	if actor.Kind() != authz.Member {
		return 0, errs.Forbidden("application_operation_forbidden", "应用身份不能执行此操作")
	}
	if err := validateMemberNotificationFilter(projectID, ""); err != nil {
		return 0, err
	}
	if len(snapshots) == 0 || len(snapshots) > maxNotificationReadSnapshots {
		return 0, invalidNotificationReadSnapshot()
	}
	ids := make([]string, 0, len(snapshots))
	mergeCounts := make([]int, 0, len(snapshots))
	seen := make(map[string]bool, len(snapshots))
	for _, snapshot := range snapshots {
		if !validInboxIdentifier.MatchString(snapshot.ID) || !validNotificationReadMergeCount(snapshot.MergeCount) || seen[snapshot.ID] {
			return 0, invalidNotificationReadSnapshot()
		}
		seen[snapshot.ID] = true
		ids = append(ids, snapshot.ID)
		mergeCounts = append(mergeCounts, snapshot.MergeCount)
	}
	tx, err := s.tx.DB().BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelReadCommitted})
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	authorization, err := s.collaborators.Inbox.Authorize(ctx, tx, actor, memberNotificationAckPermission)
	if err != nil {
		return 0, err
	}
	scopes, err := lockMemberNotificationWrite(ctx, authorization, ids, projectID)
	if err != nil {
		return 0, err
	}
	count, err := markVisibleMemberNotificationsRead(ctx, authorization, ids, mergeCounts, projectID, scopes)
	if err != nil {
		return 0, err
	}
	return count, tx.Commit()
}

type memberNotificationWriteScopes struct {
	projects []string
	spaces   []string
}

const memberNotificationWriteSelection = `notification.id=ANY($3::text[])`

func validNotificationReadMergeCount(mergeCount int) bool {
	return mergeCount > 0 && mergeCount <= math.MaxInt32
}

func invalidNotificationReadSnapshot() error {
	return errs.Invalid("invalid_notification_read_snapshot", "请提供已收到的通知 ID 和合并次数")
}

func lockMemberNotificationWrite(ctx context.Context, authorization authz.Context[sql.Tx], notificationIDs []string, projectID string) (memberNotificationWriteScopes, error) {
	var scopes memberNotificationWriteScopes
	tx := authorization.Transaction()
	tenantID, memberID := authorization.TenantID(), authorization.Subject().MemberID()
	// Match member deactivation's order (tenant, projects, spaces). These shared
	// source locks keep records, project rosters and space review policy stable.
	visibility := memberNotificationVisibilityStart +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) +
		memberNotificationVisibilityDeleted +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.Deleted) + `))))`
	rows, err := tx.QueryContext(ctx, `SELECT project.id FROM projects project
		WHERE project.tenant_id=$1 AND ($4::text='' OR project.id=$4) AND project_scope_is_active(project.tenant_id,project.id)
		AND EXISTS (SELECT 1`+memberNotificationFrom+` WHERE `+visibility+`
			AND notification_project.id=project.id AND `+memberNotificationWriteSelection+`)
		ORDER BY project.id COLLATE "C" FOR SHARE OF project`, tenantID, memberID, notificationIDs, projectID)
	if err != nil {
		return scopes, err
	}
	scopes.projects, err = platformdb.ScanRows(rows, scanMemberNotificationScopeID)
	if err != nil {
		return scopes, err
	}
	if projectID == "" || len(scopes.projects) != 0 {
		rows, err = tx.QueryContext(ctx, `SELECT space.id FROM spaces space
		WHERE space.tenant_id=$1 AND space.deleted_at IS NULL AND space.id IN (
			SELECT COALESCE(access.space_id,notification_project.space_id)`+memberNotificationFrom+` WHERE `+visibility+`
			AND (($4::text='' AND notification.kind='space_access_review')
				OR (project_access.notification_id IS NOT NULL AND notification_project.id=ANY($5::text[])))
			AND `+memberNotificationWriteSelection+`)
		ORDER BY space.id COLLATE "C" FOR SHARE OF space`, tenantID, memberID, notificationIDs, projectID, scopes.projects)
		if err != nil {
			return scopes, err
		}
		scopes.spaces, err = platformdb.ScanRows(rows, scanMemberNotificationScopeID)
	}
	if err != nil || len(scopes.projects) == 0 {
		return scopes, err
	}
	// Use the same policy groups as a work-item write, including groups of
	// related record types. Acquire all applicable groups before header locks.
	rows, err = tx.QueryContext(ctx, `SELECT g.id FROM tenant_permission_groups g
		WHERE g.tenant_id=$1 AND EXISTS (SELECT 1`+memberNotificationFrom+`
			JOIN entity_types kind ON (kind.tenant_id,kind.project_id,kind.id)=(r.tenant_id,r.project_id,r.type_id)
			JOIN projects project ON (project.tenant_id,project.id)=(r.tenant_id,r.project_id)
			WHERE (notification.tenant_id,notification.recipient_member_id)=($1,$2)
				AND (agent.id IS NOT NULL OR notification.kind IN ('automation_work_item','followed_work_item','comment_mention','comment_reply','review_issue','work_item_assigned','work_item_node_assigned','work_item_due')) AND `+memberNotificationWriteSelection+`
				AND r.project_id=ANY($4::text[]) AND recipient.role<>'admin'
				AND (g.space_id IS NULL OR g.space_id=project.space_id)
				AND g.id=ANY(kind.read_group_ids || `+authzsql.RecordAudienceGroupIDsSQL+`))
		ORDER BY g.id FOR SHARE OF g`, tenantID, memberID, notificationIDs, scopes.projects)
	if err != nil {
		return scopes, err
	}
	if _, err := platformdb.ScanRows(rows, scanMemberNotificationScopeID); err != nil {
		return scopes, err
	}
	return scopes, LockMemberNotificationRecipientsTx(ctx, tx, tenantID, scopes.projects, []string{memberID})
}

func scanMemberNotificationScopeID(row platformdb.RowScanner) (string, error) {
	var id string
	err := row.Scan(&id)
	return id, err
}

const memberNotificationScopeLocks = `(notification_project.id IS NULL OR notification_project.id=ANY($4::text[]))
	AND (notification.kind<>'space_access_review' OR access.space_id=ANY($5::text[]))
	AND (project_access.notification_id IS NULL OR notification_project.space_id=ANY($5::text[]))`

func markVisibleMemberNotificationsRead(ctx context.Context, authorization authz.Context[sql.Tx], notificationIDs []string,
	mergeCounts []int, projectID string, scopes memberNotificationWriteScopes,
) (int64, error) {
	visibility := memberNotificationVisibilityStart +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.NotDeleted) +
		memberNotificationVisibilityDeleted +
		authzsql.RowVisible(authzsql.Table("r"), authzsql.Ref("recipient.member_id"), authzsql.Ref("recipient.role='admin'"), authzsql.Deleted) + `))))`
	result, err := authorization.Transaction().ExecContext(ctx, `WITH target AS MATERIALIZED (
		SELECT notification.id, notification.merge_count`+memberNotificationFrom+` WHERE `+visibility+`
			AND (notification.id,notification.merge_count) IN (SELECT id,merge_count FROM unnest($3::text[],$7::integer[]) AS snapshot(id,merge_count))
			AND ($6::text='' OR notification_project.id=$6)
			AND notification.read_at IS NULL AND `+memberNotificationScopeLocks+`
		ORDER BY notification.id COLLATE "C" FOR UPDATE OF notification
	) UPDATE member_notifications notification SET read_at=clock_timestamp() FROM target
		WHERE (notification.tenant_id,notification.recipient_member_id,notification.id)=($1,$2,target.id)
			AND notification.merge_count=target.merge_count AND notification.read_at IS NULL`,
		authorization.TenantID(), authorization.Subject().MemberID(), notificationIDs, scopes.projects, scopes.spaces, projectID, mergeCounts)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func memberNotificationMissing() error {
	return errs.NotFound("member_notification_not_found", "通知不存在或无法访问")
}

type memberNotificationPosition struct {
	Scope string     `json:"scope"`
	At    *time.Time `json:"at"`
	ID    string     `json:"id"`
}

func decodeMemberNotificationPosition(cursor, scope string) (memberNotificationPosition, error) {
	if cursor == "" {
		return memberNotificationPosition{}, nil
	}
	invalidCursor := errs.Invalid("invalid_cursor", "成员通知的分页标识无效")
	if len(cursor) > 512 {
		return memberNotificationPosition{}, invalidCursor
	}
	raw, err := base64.RawURLEncoding.DecodeString(cursor)
	if err != nil {
		return memberNotificationPosition{}, invalidCursor
	}
	var position memberNotificationPosition
	if err := json.Unmarshal(raw, &position); err != nil || position.Scope != scope || position.At == nil || position.At.IsZero() ||
		!validInboxIdentifier.MatchString(position.ID) {
		return memberNotificationPosition{}, invalidCursor
	}
	return position, nil
}

func memberNotificationPageLimit(limit int) (int, error) {
	if limit == 0 {
		return 50, nil
	}
	if limit < 1 || limit > 100 {
		return 0, errs.Invalid("invalid_limit", "每页工作项数量须为 1 至 100")
	}
	return limit, nil
}
