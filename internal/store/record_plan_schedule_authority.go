package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
)

func completeScheduleAuthorityRequired() error {
	return &Error{Status: 403, Code: "record_plan_schedule_authority_required",
		Message: "完整排期需要当前租户管理员及相关项目的直接管理员权限"}
}

func authorizeScheduleTopology(ctx context.Context, tx *sql.Tx, actor Principal, write bool) (context.Context, error) {
	if actor.IsApplication() {
		return ctx, applicationOperationForbidden()
	}
	return authorizePlanTopologyForCommand(ctx, tx, actor, write, completeScheduleAuthorityRequired())
}

func authorizePlanTopologyForCommand(ctx context.Context, tx *sql.Tx, actor Principal, write bool, denied error) (context.Context, error) {
	topology, err := authorizePlanTopology(ctx, tx, actor, write)
	var problem *Error
	if errors.As(err, &problem) && problem.Code == "record_plan_topology_admin_required" {
		return ctx, denied
	}
	return topology, err
}

func requireCompleteScheduleProjectAdmin(ctx context.Context, tx *sql.Tx, actor Principal, projectID string, lock bool) (int64, error) {
	return requireCompleteProjectAdmin(ctx, tx, actor, projectID, lock, completeScheduleAuthorityRequired())
}

func completeScheduleProjectRevisions(ctx context.Context, tx *sql.Tx, actor Principal, projects []string, write bool) (map[string]int64, error) {
	ordered := slices.Clone(projects)
	slices.Sort(ordered)
	revisions := make(map[string]int64, len(ordered))
	for _, projectID := range slices.Compact(ordered) {
		revision, err := requireCompleteScheduleProjectAdmin(ctx, tx, actor, projectID, write)
		if err != nil {
			return nil, err
		}
		revisions[projectID] = revision
	}
	return revisions, nil
}

func (s *Store) writeCompleteRecordPlanSchedule(ctx context.Context, actor Principal, projectID string,
	command func(context.Context, recordAccess, int64) error,
) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	return s.writePlanTopologyProject(ctx, actor, projectID, completeScheduleAuthorityRequired(), command)
}

func (s *Store) writePlanTopologyProject(ctx context.Context, actor Principal, projectID string, denied error,
	command func(context.Context, recordAccess, int64) error,
) error {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	ctx, err = authorizePlanTopologyForCommand(ctx, tx, actor, true, denied)
	if err != nil {
		return err
	}
	revision, err := requireCompleteProjectAdmin(ctx, tx, actor, projectID, true, denied)
	if err != nil {
		return err
	}
	access := newRecordAccess(tx, actor, projectID)
	access.admin, access.writing = true, true
	if err := command(ctx, access, revision); err != nil {
		return err
	}
	return tx.Commit()
}
