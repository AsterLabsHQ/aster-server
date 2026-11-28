package store

import (
	"context"
	"database/sql"
)

func (s *Store) QuerySpaceWorkloadTimeline(ctx context.Context, actor Principal, spaceID string,
	input PanoramaWorkloadTimelineInput,
) (PanoramaWorkloadTimelinePage, error) {
	if actor.IsApplication() {
		return PanoramaWorkloadTimelinePage{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(spaceID) || input.Scope != "team" || len(input.TeamIDs) == 0 && len(input.MemberIDs) == 0 {
		return PanoramaWorkloadTimelinePage{}, invalid("invalid_panorama_workload_timeline", "查询全部排期须指定空间及团队或成员")
	}
	if input.UseViewDefaults || input.IncludeDirectSubtasks {
		return PanoramaWorkloadTimelinePage{}, invalid("invalid_panorama_workload_timeline", "全部排期使用当次设置，并直接统计范围内的普通任务，请省略 useViewDefaults 和 includeDirectSubtasks")
	}
	if err := normalizePanoramaWorkloadTimelineInput(&input); err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	defer tx.Rollback()
	if _, err := spaceAccess(ctx, tx, actor, spaceID, false); err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	projectIDs, err := loadSpaceWorkloadProjectIDs(ctx, tx, actor, input.MemberIDs)
	if err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	teams, rosterFingerprint, err := loadPanoramaWorkloadTimelineMemberScope(ctx, tx, actor, spaceID, projectIDs, input)
	if err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	sources, err := loadSpaceWorkloadSources(ctx, tx, actor, teams)
	if err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	if err := validatePanoramaWorkloadQuerySources(input.NodeFilters, sources, false); err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	// Ad hoc timelines share projection and cursor handling with saved views.
	// The scope prefix cannot be used in a persisted view ID.
	scope := PanoramaView{ID: "space:" + spaceID}
	page, err := queryPanoramaWorkloadTimeline(ctx, tx, actor, scope, sources, input, input, teams, rosterFingerprint)
	if err != nil {
		return PanoramaWorkloadTimelinePage{}, err
	}
	return page, tx.Commit()
}
