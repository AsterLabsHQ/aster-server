// Package definition projects access requests under the caller's current authority.
package definition

import (
	"context"
	"database/sql"
	"errors"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	definitionquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/definition"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// The same columns are returned by the command's INSERT and UPDATE.
const ProjectAccessRequestColumns = `id, applicant_member_id, applicant_name, requested_role,
	reason, status, revision, created_at, COALESCE(granted_role,''), COALESCE(decided_by_member_id,''),
	COALESCE(decided_by_name,''), decided_at`

func ScanProjectAccessRequest(row platformdb.RowScanner) (definitionbiz.ProjectAccessRequest, error) {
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

func ProjectAccessAvailability(scope definitionbiz.ProjectAccessScope) definitionbiz.ProjectAccessAvailability {
	return definitionbiz.ProjectAccessAvailability{
		ProjectName:      scope.ProjectName,
		Member:           scope.ProjectRole != "",
		CanRequest:       scope.CheckSubmission() == nil,
		PendingRequestID: scope.PendingRequestID,
	}
}

func ProjectAccessRequestDetail(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, requestID string, scope definitionbiz.ProjectAccessScope) (definitionbiz.ProjectAccessRequest, error) {
	r, err := ScanProjectAccessRequest(tx.QueryRowContext(ctx, `SELECT `+ProjectAccessRequestColumns+`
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

func ProjectAccessRequests(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID string,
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
	const start = `SELECT ` + ProjectAccessRequestColumns + ` FROM project_access_requests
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
		r, err := ScanProjectAccessRequest(row)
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
