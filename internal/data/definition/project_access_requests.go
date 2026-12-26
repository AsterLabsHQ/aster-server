package definition

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
	notificationmodel "github.com/AsterLabsHQ/aster-server/internal/biz/notification/model"
	accessquery "github.com/AsterLabsHQ/aster-server/internal/data/query/definition"
)

func (s *Service) SubmitProjectAccessRequest(ctx context.Context, actor definitionbiz.Actor, projectID, key string,
	input definitionbiz.SubmitProjectAccessRequestInput,
) (definitionbiz.ProjectAccessRequest, error) {
	var empty definitionbiz.ProjectAccessRequest
	if actor.Kind() != authz.Member {
		return empty, applicationOperationForbidden()
	}
	input, err := input.Normalize(key)
	if err != nil {
		return empty, err
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectAccessRequest, error) {
		scope, err := lockProjectAccess(ctx, tx, actor, projectID, "", "project_access_request.submit")
		if err != nil {
			return empty, err
		}
		existing, err := accessquery.ScanProjectAccessRequest(tx.QueryRowContext(ctx, `SELECT `+accessquery.ProjectAccessRequestColumns+`
			FROM project_access_requests WHERE (tenant_id,project_id,applicant_member_id,idempotency_key)=($1,$2,$3,$4)`,
			actor.TenantID(), projectID, actor.MemberID(), key))
		if err == nil {
			return input.Replay(existing)
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return empty, err
		}
		if err := scope.CheckSubmission(); err != nil {
			return empty, err
		}
		rows, err := tx.QueryContext(ctx, `SELECT DISTINCT reviewer.member_id`+projectAccessReviewers+` ORDER BY reviewer.member_id`,
			actor.TenantID(), projectID, scope.SpaceID, actor.MemberID())
		recipients, err := querySpaceRows(rows, err, func(row scanner) (string, error) {
			var id string
			err := row.Scan(&id)
			return id, err
		})
		if err != nil {
			return empty, err
		}
		if len(recipients) == 0 {
			return empty, definitionbiz.ProjectAccessHidden()
		}
		id, err := platformid.NewString()
		if err != nil {
			return empty, err
		}
		name, err := spaceMemberName(ctx, tx, actor.TenantID(), actor.MemberID())
		if err != nil {
			return empty, err
		}
		request, err := accessquery.ScanProjectAccessRequest(tx.QueryRowContext(ctx, `INSERT INTO project_access_requests
			(tenant_id,project_id,id,applicant_member_id,applicant_name,requested_role,reason,idempotency_key)
			VALUES ($1,$2,$3,$4,$5,$6,$7,$8) RETURNING `+accessquery.ProjectAccessRequestColumns,
			actor.TenantID(), projectID, id, actor.MemberID(), name, input.RequestedRole, input.Reason, key))
		if err != nil {
			return empty, err
		}
		return request, s.recordProjectAccessRequest(ctx, tx, actor, projectID, request, "project.access_request_submitted", recipients)
	})
}

func (s *Service) DecideProjectAccessRequest(ctx context.Context, actor definitionbiz.Actor, projectID, requestID string,
	input definitionbiz.DecideProjectAccessRequestInput,
) (definitionbiz.ProjectAccessRequest, error) {
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectAccessRequest, error) {
		var empty definitionbiz.ProjectAccessRequest
		scope, err := lockProjectAccess(ctx, tx, actor, projectID, requestID, "project_access_request.decide")
		if err != nil {
			return empty, err
		}
		if !scope.Reviewer() {
			return empty, definitionbiz.ProjectAccessHidden()
		}
		current, err := lockProjectAccessRequest(ctx, tx, actor, projectID, requestID, true)
		if err != nil {
			return empty, err
		}
		var eligible bool
		if input.Decision == "approve" && current.Status == "pending" {
			err = tx.QueryRowContext(ctx, `SELECT EXISTS (
				SELECT 1 FROM space_effective_members sm
				JOIN tenant_members m ON (m.tenant_id,m.id)=(sm.tenant_id,sm.member_id)
				WHERE (sm.tenant_id,sm.space_id,sm.member_id)=($1,$2,$3) AND m.kind='human' AND m.status='active'
			)`, actor.TenantID(), scope.SpaceID, current.ApplicantMemberID).Scan(&eligible)
			if err != nil {
				return empty, err
			}
		}
		next, err := input.Decide(current, actor.MemberID(), eligible)
		if err != nil || next.Revision == current.Revision {
			return next, err
		}
		next.DecidedByName, err = spaceMemberName(ctx, tx, actor.TenantID(), actor.MemberID())
		if err != nil {
			return empty, err
		}
		if next.Status == "approved" {
			if _, err := s.writeProjectMemberTx(ctx, tx, actor, projectID, next.ApplicantMemberID, next.GrantedRole, true); err != nil {
				return empty, err
			}
		}
		return s.finishProjectAccessRequest(ctx, tx, actor, projectID, next, "project.access_request_decided", []string{next.ApplicantMemberID})
	})
}

func (s *Service) WithdrawProjectAccessRequest(ctx context.Context, actor definitionbiz.Actor, projectID, requestID string,
	input definitionbiz.WithdrawProjectAccessRequestInput,
) (definitionbiz.ProjectAccessRequest, error) {
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.ProjectAccessRequest, error) {
		if _, err := lockProjectAccess(ctx, tx, actor, projectID, requestID, "project_access_request.withdraw"); err != nil {
			return definitionbiz.ProjectAccessRequest{}, err
		}
		current, err := lockProjectAccessRequest(ctx, tx, actor, projectID, requestID, false)
		if err != nil {
			return definitionbiz.ProjectAccessRequest{}, err
		}
		next, err := input.Withdraw(current, actor.MemberID())
		if err != nil || next.Revision == current.Revision {
			return next, err
		}
		return s.finishProjectAccessRequest(ctx, tx, actor, projectID, next, "project.access_request_withdrawn", nil)
	})
}

func lockProjectAccessRequest(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, requestID string, review bool) (definitionbiz.ProjectAccessRequest, error) {
	request, err := accessquery.ScanProjectAccessRequest(tx.QueryRowContext(ctx, `SELECT `+accessquery.ProjectAccessRequestColumns+`
		FROM project_access_requests WHERE (tenant_id,project_id,id)=($1,$2,$3)
			AND (applicant_member_id=$4 OR $5) FOR UPDATE`, actor.TenantID(), projectID, requestID, actor.MemberID(), review))
	if errors.Is(err, sql.ErrNoRows) {
		return definitionbiz.ProjectAccessRequest{}, definitionbiz.ProjectAccessHidden()
	}
	return request, err
}

func (s *Service) finishProjectAccessRequest(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID string,
	next definitionbiz.ProjectAccessRequest, eventType string, recipients []string,
) (definitionbiz.ProjectAccessRequest, error) {
	request, err := accessquery.ScanProjectAccessRequest(tx.QueryRowContext(ctx, `UPDATE project_access_requests
		SET status=$5, revision=revision+1, granted_role=NULLIF($6,''), decided_by_member_id=NULLIF($7,''),
			decided_by_name=NULLIF($8,''), decided_at=clock_timestamp()
		WHERE (tenant_id,project_id,id,revision)=($1,$2,$3,$4) AND status='pending'
		RETURNING `+accessquery.ProjectAccessRequestColumns, actor.TenantID(), projectID, next.ID, next.Revision-1,
		next.Status, next.GrantedRole, next.DecidedByMemberID, next.DecidedByName))
	if errors.Is(err, sql.ErrNoRows) {
		return definitionbiz.ProjectAccessRequest{}, definitionbiz.StaleProjectAccessRequest()
	}
	if err != nil {
		return definitionbiz.ProjectAccessRequest{}, err
	}
	return request, s.recordProjectAccessRequest(ctx, tx, actor, projectID, request, eventType, recipients)
}

func (s *Service) recordProjectAccessRequest(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID string,
	request definitionbiz.ProjectAccessRequest, eventType string, recipients []string,
) error {
	kind, at := notificationmodel.ProjectAccessReviewNotification, request.CreatedAt
	if request.DecidedAt != nil {
		kind, at = notificationmodel.ProjectAccessResultNotification, *request.DecidedAt
	}
	if s.appendSpaceAccessNotification == nil {
		return errors.New("project access notification writer is required")
	}
	if err := s.appendSpaceAccessNotification(ctx, tx, notificationmodel.SpaceAccessNotificationWrite{
		TenantID: actor.TenantID(), ProjectID: projectID, RequestID: request.ID, ApplicantMemberID: request.ApplicantMemberID,
		Kind: kind, Status: request.Status, Recipients: recipients, OccurredAt: at,
	}); err != nil {
		return err
	}
	return s.appendProjectEvent(ctx, tx, actor, projectID, eventType,
		eventResource{Type: "project_access_request", ID: request.ID, Revision: request.Revision},
		map[string]any{"status": request.Status})
}

// Direct membership edits and invitation grants supersede pending applications.
func (s *Service) closeMemberProjectAccessRequest(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, projectID, memberID string) error {
	request, err := accessquery.ScanProjectAccessRequest(tx.QueryRowContext(ctx, `UPDATE project_access_requests
		SET status='closed', revision=revision+1, decided_at=clock_timestamp()
		WHERE (tenant_id,project_id,applicant_member_id)=($1,$2,$3) AND status='pending'
		RETURNING `+accessquery.ProjectAccessRequestColumns, actor.TenantID(), projectID, memberID))
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	return s.recordProjectAccessRequest(ctx, tx, actor, projectID, request, "project.access_request_closed", []string{memberID})
}

// Recycle already holds every affected project. Retire notices in bulk without opening a deleted project.
func (s *Service) closeRecycledProjectAccessRequests(ctx context.Context, tx *sql.Tx, tenantID, projectID, spaceID string) error {
	const closeRequests = `WITH closed AS (
		UPDATE project_access_requests SET status='closed', revision=revision+1, decided_at=clock_timestamp()
		WHERE tenant_id=$1 AND status='pending' AND `
	const projects = ` RETURNING project_id
	) SELECT DISTINCT project_id FROM closed`
	var rows *sql.Rows
	var err error
	if projectID != "" {
		rows, err = tx.QueryContext(ctx, closeRequests+`project_id=$2`+projects, tenantID, projectID)
	} else {
		rows, err = tx.QueryContext(ctx, closeRequests+`project_id IN (
			SELECT id FROM projects WHERE (tenant_id,space_id)=($1,$2))`+projects, tenantID, spaceID)
	}
	ids, err := querySpaceRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil || len(ids) == 0 {
		return err
	}
	if s.appendSpaceAccessNotification == nil {
		return errors.New("project access notification writer is required")
	}
	return s.appendSpaceAccessNotification(ctx, tx, notificationmodel.SpaceAccessNotificationWrite{
		TenantID: tenantID, ProjectIDs: ids, Kind: notificationmodel.ProjectAccessResultNotification, Status: "closed",
	})
}
