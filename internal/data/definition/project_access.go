package definition

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	definitionquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/definition"
	"github.com/AsterLabsHQ/aster-server/internal/data/authzread"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

func (s *Service) ProjectAccessAvailability(ctx context.Context, actor definitionbiz.Actor, projectID string) (definitionbiz.ProjectAccessAvailability, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectAccessAvailability, error) {
		scope, err := projectAccessScope(ctx, tx, actor, projectID, "project_access_request.read")
		if err != nil {
			return definitionbiz.ProjectAccessAvailability{}, err
		}
		return projectAccessAvailability(scope), nil
	})
}

func (s *Service) ProjectAccessRequestDetail(ctx context.Context, actor definitionbiz.Actor, projectID, requestID string) (definitionbiz.ProjectAccessRequest, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectAccessRequest, error) {
		scope, err := projectAccessScope(ctx, tx, actor, projectID, "project_access_request.read")
		if err != nil {
			return definitionbiz.ProjectAccessRequest{}, err
		}
		return projectAccessRequestDetail(ctx, tx, actor, projectID, requestID, scope)
	})
}

func (s *Service) ProjectAccessRequests(ctx context.Context, actor definitionbiz.Actor, projectID string, query definitionquery.ProjectAccessRequestQuery) (definitionquery.ProjectAccessRequestPage, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) (definitionquery.ProjectAccessRequestPage, error) {
		scope, err := projectAccessScope(ctx, tx, actor, projectID, "project_access_request.read")
		if err != nil {
			return definitionquery.ProjectAccessRequestPage{}, err
		}
		return projectAccessRequests(ctx, tx, actor, projectID, scope, query)
	})
}

// The same columns are returned by the command's INSERT and UPDATE.
const projectAccessRequestColumns = `id, applicant_member_id, applicant_name, requested_role,
	reason, status, revision, created_at, COALESCE(granted_role,''), COALESCE(decided_by_member_id,''),
	COALESCE(decided_by_name,''), decided_at`

func scanProjectAccessRequest(row platformdb.RowScanner) (definitionbiz.ProjectAccessRequest, error) {
	var r definitionbiz.ProjectAccessRequest
	err := row.Scan(&r.ID, &r.ApplicantMemberID, &r.ApplicantName, &r.RequestedRole, &r.Reason, &r.Status,
		&r.Revision, &r.CreatedAt, &r.GrantedRole, &r.DecidedByMemberID, &r.DecidedByName, &r.DecidedAt)
	if err == nil {
		r.CreatedAt = r.CreatedAt.UTC()
		if r.DecidedAt != nil {
			at := r.DecidedAt.UTC()
			r.DecidedAt = &at
		}
	}
	return r, err
}

func projectAccessAvailability(scope definitionbiz.ProjectAccessScope) definitionbiz.ProjectAccessAvailability {
	return definitionbiz.ProjectAccessAvailability{
		ProjectName:      scope.ProjectName,
		Member:           scope.ProjectRole != "",
		CanRequest:       scope.CheckSubmission() == nil,
		PendingRequestID: scope.PendingRequestID,
	}
}

func projectAccessRequestDetail(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, requestID string, scope definitionbiz.ProjectAccessScope) (definitionbiz.ProjectAccessRequest, error) {
	r, err := scanProjectAccessRequest(tx.QueryRowContext(ctx, `SELECT `+projectAccessRequestColumns+`
		FROM project_access_requests WHERE (tenant_id,project_id,id)=($1,$2,$3)
		AND (applicant_member_id=$4 OR $5)`, actor.TenantID(), projectID, requestID, actor.MemberID(), scope.Reviewer()))
	if errors.Is(err, sql.ErrNoRows) {
		return definitionbiz.ProjectAccessRequest{}, definitionbiz.ProjectAccessHidden()
	}
	if r.ApplicantMemberID == actor.MemberID() {
		r = r.ForApplicant()
	}
	return r, err
}

func projectAccessRequests(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID string,
	scope definitionbiz.ProjectAccessScope, query definitionquery.ProjectAccessRequestQuery,
) (definitionquery.ProjectAccessRequestPage, error) {
	var page definitionquery.ProjectAccessRequestPage
	pos, err := query.Position(actor, projectID)
	if err != nil {
		return page, err
	}
	if query.View == "review" && !scope.Reviewer() {
		return page, definitionbiz.ProjectAccessHidden()
	}

	// Keep the equality prefix and seek separate for each index, including generic plans.
	const start = `SELECT ` + projectAccessRequestColumns + ` FROM project_access_requests
		WHERE (tenant_id,project_id)=($1,$2) AND (created_at,id)<(COALESCE($3::timestamptz,'infinity'),$4)`
	const end = ` ORDER BY created_at DESC,id DESC LIMIT $5`
	var rows *sql.Rows
	switch {
	case query.View == "review":
		rows, err = tx.QueryContext(ctx, start+` AND status=$6 AND applicant_member_id<>$7`+end,
			actor.TenantID(), projectID, pos.At, pos.ID, query.Limit+1, query.Status, actor.MemberID())
	case query.Status != "":
		rows, err = tx.QueryContext(ctx, start+` AND applicant_member_id=$6 AND status=$7`+end,
			actor.TenantID(), projectID, pos.At, pos.ID, query.Limit+1, actor.MemberID(), query.Status)
	default:
		rows, err = tx.QueryContext(ctx, start+` AND applicant_member_id=$6`+end,
			actor.TenantID(), projectID, pos.At, pos.ID, query.Limit+1, actor.MemberID())
	}
	if err != nil {
		return page, err
	}
	items, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (definitionbiz.ProjectAccessRequest, error) {
		r, err := scanProjectAccessRequest(row)
		if r.ApplicantMemberID == actor.MemberID() {
			r = r.ForApplicant()
		}
		return r, err
	})
	if err != nil {
		return page, err
	}
	page.Items = items
	if len(items) > query.Limit {
		page.Items = items[:query.Limit]
		page.NextCursor, err = pos.Next(page.Items[query.Limit-1])
	}
	return page, err
}

// Readers share a repeatable snapshot. Writers repeat this check after all locks.
func projectAccessScope(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, permission string) (definitionbiz.ProjectAccessScope, error) {
	var scope definitionbiz.ProjectAccessScope
	if actor.Kind() != authz.Member {
		return scope, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(projectID) {
		return scope, definitionbiz.ProjectAccessHidden()
	}
	authorization, err := projectAuthorizationContext(tx, actor, projectID, permission)
	if err != nil {
		return scope, err
	}
	err = authorization.Transaction().QueryRowContext(ctx, `SELECT p.name, p.space_id, p.access_requests_enabled,
			COALESCE(pm.role,''), COALESCE(sm.role,''),
			EXISTS (SELECT 1 FROM project_access_requests
				WHERE (tenant_id,project_id,applicant_member_id)=($1,$2,$3)),
			COALESCE((SELECT id FROM project_access_requests
				WHERE (tenant_id,project_id,applicant_member_id)=($1,$2,$3) AND status='pending'),'')
		FROM projects p
		JOIN active_spaces space ON (space.tenant_id,space.id)=(p.tenant_id,p.space_id)
		JOIN tenant_members m ON (m.tenant_id,m.id)=(p.tenant_id,$3) AND m.kind='human' AND m.status='active'
		JOIN users u ON u.id=m.user_id AND u.status='active'
		LEFT JOIN project_members pm ON (pm.tenant_id,pm.project_id,pm.member_id)=(p.tenant_id,p.id,m.id)
		LEFT JOIN LATERAL (
			SELECT role FROM space_effective_members WHERE (tenant_id,space_id,member_id)=($1,p.space_id,$3) LIMIT 1
		) sm ON true
		WHERE (p.tenant_id,p.id)=($1,$2) AND p.deleted_at IS NULL`,
		authorization.TenantID(), authorization.ProjectID(), authorization.Subject().MemberID()).
		Scan(&scope.ProjectName, &scope.SpaceID, &scope.Enabled, &scope.ProjectRole, &scope.SpaceRole, &scope.HasHistory, &scope.PendingRequestID)
	// The write path resolves the actual recipients under lock.
	if err == nil && permission == "project_access_request.read" && scope.CheckSubmission() == nil {
		err = tx.QueryRowContext(ctx, `SELECT NOT EXISTS (SELECT 1`+projectAccessReviewers+`)`,
			actor.TenantID(), projectID, scope.SpaceID, actor.MemberID()).Scan(&scope.NoReviewer)
	}
	if errors.Is(err, sql.ErrNoRows) || err == nil && !scope.Visible() {
		return definitionbiz.ProjectAccessScope{}, definitionbiz.ProjectAccessHidden()
	}
	return scope, err
}

const projectAccessReviewers = `
	FROM (
		SELECT member_id FROM project_members WHERE (tenant_id,project_id)=($1,$2) AND role='admin'
		UNION ALL
		SELECT member_id FROM space_effective_members WHERE (tenant_id,space_id)=($1,$3) AND role='admin'
	) reviewer
	JOIN tenant_members m ON (m.tenant_id,m.id)=($1,reviewer.member_id) AND m.kind='human' AND m.status='active'
	JOIN users u ON u.id=m.user_id AND u.status='active'
	WHERE reviewer.member_id<>$4`

func lockProjectAccess(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, requestID, permission string) (definitionbiz.ProjectAccessScope, error) {
	var empty definitionbiz.ProjectAccessScope
	if actor.Kind() != authz.Member {
		return empty, applicationOperationForbidden()
	}
	if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
		return empty, err
	}
	scope, err := projectAccessScope(ctx, tx, actor, projectID, permission)
	if err != nil {
		return empty, err
	}
	// Never pin someone else's account on the strength of a guessed request ID.
	ids := []string{actor.MemberID()}
	if permission == "project_access_request.decide" {
		if !scope.Reviewer() {
			return empty, definitionbiz.ProjectAccessHidden()
		}
		var applicant string
		err := tx.QueryRowContext(ctx, `SELECT applicant_member_id FROM project_access_requests
			WHERE (tenant_id,project_id,id)=($1,$2,$3)`, actor.TenantID(), projectID, requestID).Scan(&applicant)
		if errors.Is(err, sql.ErrNoRows) {
			return empty, definitionbiz.ProjectAccessHidden()
		}
		if err != nil {
			return empty, err
		}
		ids = append(ids, applicant)
	}
	if err := authzread.ShareMemberIdentities(ctx, tx, actor.TenantID(), ids...); err != nil {
		return empty, err
	}
	// Membership, settings and recycling all take the project before its space.
	var spaceID string
	err = tx.QueryRowContext(ctx, `SELECT space_id FROM projects
		WHERE (tenant_id,id)=($1,$2) AND deleted_at IS NULL FOR UPDATE`, actor.TenantID(), projectID).Scan(&spaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return empty, definitionbiz.ProjectAccessHidden()
	}
	if err != nil {
		return empty, err
	}
	if _, err := tx.ExecContext(ctx, `SELECT id FROM spaces WHERE (tenant_id,id)=($1,$2) FOR SHARE`, actor.TenantID(), spaceID); err != nil {
		return empty, err
	}
	return projectAccessScope(ctx, tx, actor, projectID, permission)
}
