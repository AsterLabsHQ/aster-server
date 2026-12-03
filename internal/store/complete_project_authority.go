package store

import (
	"context"
	"database/sql"
	"errors"
)

func recordLifecycleTopologyAuthorityRequired() error {
	return &Error{Code: "record_lifecycle_topology_authority_required", Message: "此操作需要租户管理员和当前项目管理员权限", Status: 403}
}

// Commands that operate on unprojected data require both a live tenant
// administrator grant and a direct administrator grant on the named project.
// A write binds the tenant membership, account and grant before project scope.
func requireCompleteProjectTenantAdmin(ctx context.Context, tx *sql.Tx, actor Principal, write bool, denied error) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	var err error
	if write {
		_, err = lockTenantAdminSubject(ctx, tx, actor)
	} else {
		_, err = tenantAdminSubject(ctx, tx, actor)
	}
	var problem *Error
	if errors.As(err, &problem) && problem.Code == "tenant_admin_required" {
		return denied
	}
	return err
}

func requireCompleteProjectAdmin(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, lock bool, denied error) (int64, error) {
	_, revision, role, err := projectRoleAccess(ctx, tx, actor, projectID, lock)
	if err != nil {
		return 0, err
	}
	if role != "admin" {
		return 0, denied
	}
	if revision == 0 {
		return 0, conflict("project_unpublished", "项目配置尚未发布")
	}
	return revision, nil
}

func (s *Store) writeCompleteProject(ctx context.Context, actor Principal, projectID string, denied error,
	command func(recordAccess, int64) error,
) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := requireCompleteProjectTenantAdmin(ctx, tx, actor, true, denied); err != nil {
		return err
	}
	revision, err := requireCompleteProjectAdmin(ctx, tx, actor, projectID, true, denied)
	if err != nil {
		return err
	}
	access := newRecordAccess(tx, actor, projectID)
	access.admin, access.writing = true, true
	if err := command(access, revision); err != nil {
		return err
	}
	return tx.Commit()
}
