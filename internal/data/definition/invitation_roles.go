package definition

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/google/uuid"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	identitybiz "github.com/AsterLabsHQ/aster-server/internal/biz/identity"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
	"github.com/AsterLabsHQ/aster-server/internal/data/jobs"
	"github.com/AsterLabsHQ/aster-server/pkg/jobrunner"
)

const invitationRolesQueue = "invitation_roles"

type refusedInvitationRoleGrant struct {
	SpaceID   string `json:"spaceId,omitempty"`
	ProjectID string `json:"projectId,omitempty"`
	Role      string `json:"role"`
	Code      string `json:"code"`
}

// AuthorizeInvitationRoleGrantTx checks whether subject may currently assign
// a requested space or project role using the definition service's own rules.
func AuthorizeInvitationRoleGrantTx(ctx context.Context, tx *sql.Tx, subject authz.Subject, grant identitybiz.InvitationRoleGrant) error {
	actor := definitionbiz.Actor{Subject: subject}
	if (grant.SpaceID == "") == (grant.ProjectID == "") {
		return invalid("invalid_invitation_role_grant", "每条角色授权须且仅须指定一个空间或项目")
	}
	if grant.SpaceID != "" {
		if spaceRoleRank(grant.Role) == 0 {
			return invalid("invalid_invitation_role_grant", "空间角色须为 admin 或 member")
		}
		_, err := requireSpaceAdmin(ctx, tx, actor, grant.SpaceID, false)
		return err
	}
	if projectRoleRank(grant.Role) == 0 {
		return invalid("invalid_invitation_role_grant", "项目角色须为 admin、editor 或 viewer")
	}
	_, err := requireConfigAdmin(ctx, tx, actor, grant.ProjectID, false)
	return err
}

// QueueInvitationRolesTx keeps the roles of an accepted invitation. It runs in
// the transaction that accepts it, so the job needs no identity table.
func QueueInvitationRolesTx(ctx context.Context, tx *sql.Tx, roles identitybiz.AcceptedInvitationRoles) error {
	grants, err := json.Marshal(roles.Grants)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO invitation_role_jobs (tenant_id, invitation_id, inviter_member_id, member_id, role_grants)
		VALUES ($1, $2, $3, $4, $5)`, roles.TenantID, roles.InvitationID, roles.InviterMemberID, roles.MemberID, string(grants))
	return err
}

// RunNextInvitationRoles applies the role grants of one accepted invitation,
// using the inviter's live space/project rights.
func (s *Service) RunNextInvitationRoles(ctx context.Context) (bool, error) {
	rows, err := s.tx.DB().QueryContext(ctx, `SELECT job.tenant_id, job.invitation_id
		FROM invitation_role_jobs job
		WHERE job.applied_at IS NULL
			AND NOT EXISTS (
				SELECT 1 FROM background_job_leases lease
				WHERE (lease.queue_kind, lease.tenant_id, lease.scope_id, lease.job_key) = ($1, job.tenant_id, '', job.invitation_id::text)
					AND (lease.blocked_at IS NOT NULL OR lease.available_at > statement_timestamp() OR lease.leased_until > statement_timestamp())
			)
		ORDER BY job.created_at, job.tenant_id, job.invitation_id
		LIMIT 16`, invitationRolesQueue)
	if err != nil {
		return false, err
	}
	type candidate struct {
		key jobs.Key
		id  uuid.UUID
	}
	candidates, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (candidate, error) {
		result := candidate{key: jobs.Key{Queue: invitationRolesQueue}}
		err := row.Scan(&result.key.TenantID, &result.id)
		result.key.ID = result.id.String()
		return result, err
	})
	if err != nil {
		return false, err
	}
	store := jobs.NewStore(s.tx.DB(), jobs.Policy{RetryBase: time.Second, RetryLimit: 5 * time.Minute})
	for _, candidate := range candidates {
		lease, err := store.Claim(ctx, candidate.key)
		if err != nil {
			return false, err
		}
		if lease == nil {
			continue
		}
		worked, err := s.runClaimedInvitationRoles(ctx, store, lease, candidate.key.TenantID, candidate.id)
		if worked || err != nil {
			return worked, err
		}
	}
	return false, nil
}

func (s *Service) runClaimedInvitationRoles(ctx context.Context, store *jobs.Store, lease *jobs.Lease, tenantID string, invitationID uuid.UUID) (bool, error) {
	ctx, stop := store.KeepAlive(ctx, lease)
	defer func() {
		stop()
		settle, cancel := jobrunner.SettlementContext(ctx)
		defer cancel()
		_ = store.Release(settle, lease)
	}()
	var worked bool
	txErr := s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockTenantDirectory(ctx, tx, tenantID, false); err != nil {
			return err
		}
		var inviterID, acceptedMemberID string
		var rawGrants []byte
		err := tx.QueryRowContext(ctx, `SELECT inviter_member_id, member_id, role_grants
			FROM invitation_role_jobs
			WHERE (tenant_id, invitation_id) = ($1, $2) AND applied_at IS NULL FOR UPDATE`,
			tenantID, invitationID).Scan(&inviterID, &acceptedMemberID, &rawGrants)
		if errors.Is(err, sql.ErrNoRows) {
			return store.Complete(ctx, tx, lease)
		}
		if err != nil {
			return err
		}
		var grants []identitybiz.InvitationRoleGrant
		if err := json.Unmarshal(rawGrants, &grants); err != nil {
			return err
		}
		worked = true
		ordered := sortInvitationRoleGrantsForLocking(grants)
		subject, err := authz.NewMemberSubject(tenantID, inviterID)
		if err != nil {
			return err
		}
		actor := definitionbiz.Actor{Subject: subject, RequestID: "invitation-roles-" + invitationID.String()}
		refused := make([]refusedInvitationRoleGrant, 0)
		for _, grant := range ordered {
			if _, err := tx.ExecContext(ctx, `SAVEPOINT invitation_role_grant`); err != nil {
				return err
			}
			var applyErr error
			switch {
			case grant.ProjectID != "" && grant.SpaceID == "":
				_, applyErr = s.setProjectMemberTx(ctx, tx, actor, grant.ProjectID, acceptedMemberID, grant.Role, true)
			case grant.SpaceID != "" && grant.ProjectID == "":
				_, applyErr = s.setSpaceMemberTx(ctx, tx, actor, grant.SpaceID, acceptedMemberID, grant.Role, true)
			default:
				applyErr = invalid("invalid_invitation_role_grant", "角色授权目标无效")
			}
			if applyErr == nil {
				if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT invitation_role_grant`); err != nil {
					return err
				}
				continue
			}
			// Only a decision about this grant is final. The job repeats after a failure.
			domain, ok := errs.As(applyErr)
			if !ok || domain.Status >= http.StatusInternalServerError {
				return applyErr
			}
			if _, err := tx.ExecContext(ctx, `ROLLBACK TO SAVEPOINT invitation_role_grant`); err != nil {
				return errors.Join(applyErr, err)
			}
			if _, err := tx.ExecContext(ctx, `RELEASE SAVEPOINT invitation_role_grant`); err != nil {
				return errors.Join(applyErr, err)
			}
			refused = append(refused, refusedInvitationRoleGrant{
				SpaceID:   grant.SpaceID,
				ProjectID: grant.ProjectID,
				Role:      grant.Role,
				Code:      domain.Code,
			})
		}
		refusedJSON, err := json.Marshal(refused)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE invitation_role_jobs SET applied_at=statement_timestamp(), refused=$3
			WHERE (tenant_id, invitation_id) = ($1, $2)`,
			tenantID, invitationID, string(refusedJSON)); err != nil {
			return err
		}
		return store.Complete(ctx, tx, lease)
	})
	if txErr == nil {
		return worked, nil
	}
	if errors.Is(txErr, jobs.ErrLeaseLost) {
		return false, nil
	}
	_, failErr := store.Fail(ctx, lease, "invitation_roles_error")
	if errors.Is(failErr, jobs.ErrLeaseLost) {
		return false, nil
	}
	return true, fmt.Errorf("invitation %s role grants: %w", invitationID, errors.Join(txErr, failErr))
}

// Keep the codebase's project-before-space lock order across all grants in one transaction.
func sortInvitationRoleGrantsForLocking(grants []identitybiz.InvitationRoleGrant) []identitybiz.InvitationRoleGrant {
	ordered := slices.Clone(grants)
	slices.SortStableFunc(ordered, func(a, b identitybiz.InvitationRoleGrant) int {
		aIsSpace := a.ProjectID == "" && a.SpaceID != ""
		bIsSpace := b.ProjectID == "" && b.SpaceID != ""
		if aIsSpace != bIsSpace {
			if !aIsSpace {
				return -1
			}
			return 1
		}
		if !aIsSpace {
			return cmp.Compare(a.ProjectID, b.ProjectID)
		}
		return cmp.Compare(a.SpaceID, b.SpaceID)
	})
	return ordered
}
