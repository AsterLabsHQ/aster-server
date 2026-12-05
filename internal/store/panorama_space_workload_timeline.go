package store

import (
	"context"
	"database/sql"
)

func (s *Store) QuerySpaceWorkloadTimeline(ctx context.Context, actor Principal, spaceID string,
	input PanoramaWorkloadTimelineInput,
) (WorkloadTimelinePage, error) {
	if actor.IsApplication() {
		return WorkloadTimelinePage{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(spaceID) || input.Scope != "team" || len(input.TeamIDs) == 0 && len(input.MemberIDs) == 0 {
		return WorkloadTimelinePage{}, invalid("invalid_panorama_workload_timeline", "查询全部排期须指定空间及团队或成员")
	}
	if input.UseViewDefaults || input.IncludeDirectSubtasks {
		return WorkloadTimelinePage{}, invalid("invalid_panorama_workload_timeline", "全部排期使用当次设置，并直接统计范围内的普通任务，请省略 useViewDefaults 和 includeDirectSubtasks")
	}
	if err := normalizePanoramaWorkloadTimelineInput(&input); err != nil {
		return WorkloadTimelinePage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return WorkloadTimelinePage{}, err
	}
	defer tx.Rollback()
	if _, err := spaceAccess(ctx, tx, actor, spaceID, false); err != nil {
		return WorkloadTimelinePage{}, err
	}
	projectIDs, err := loadSpaceWorkloadProjectIDs(ctx, tx, actor, input.MemberIDs)
	if err != nil {
		return WorkloadTimelinePage{}, err
	}
	teams, err := loadPanoramaWorkloadTimelineMemberScope(ctx, tx, actor, spaceID, projectIDs, input)
	if err != nil {
		return WorkloadTimelinePage{}, err
	}
	sources, err := loadSpaceWorkloadSources(ctx, tx, actor, teams)
	if err != nil {
		return WorkloadTimelinePage{}, err
	}
	if err := validatePanoramaWorkloadQuerySources(input.NodeFilters, sources, false); err != nil {
		return WorkloadTimelinePage{}, err
	}
	// Ad hoc timelines share projection and cursor handling with saved views.
	// The scope prefix cannot be used in a persisted view ID.
	page, _, err := s.queryPanoramaWorkloadTimeline(ctx, tx, actor, "space:"+spaceID, sources, input, input, teams)
	if err != nil {
		return WorkloadTimelinePage{}, err
	}
	return page, tx.Commit()
}
