package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
)

type PanoramaWorkloadNavigationPublication struct {
	Revision  PanoramaSettingsRevision `json:"revision"`
	Published bool                     `json:"published"`
}

func panoramaWorkloadNavigationAccessEligible(settings ViewAccessSettings) bool {
	return settings.Mode == panoramaAccessSpace &&
		!slices.ContainsFunc(settings.Grants, func(grant ViewAccessGrant) bool { return grant.Role == "collaborator" }) &&
		!slices.ContainsFunc(settings.GroupGrants, func(grant ViewAccessGroupGrant) bool { return grant.Role == "collaborator" })
}

func (s *Store) SetPanoramaWorkloadNavigation(ctx context.Context, actor Principal, viewID string,
	input PanoramaWorkloadNavigationPublication,
) (PanoramaWorkloadNavigationPublication, error) {
	if actor.IsApplication() {
		return PanoramaWorkloadNavigationPublication{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(viewID) || !ValidPanoramaSettingsRevision(input.Revision) {
		return PanoramaWorkloadNavigationPublication{}, invalid("invalid_panorama_view_revision", "请选择有效的全景视图和当前修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PanoramaWorkloadNavigationPublication{}, err
	}
	defer tx.Rollback()
	if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
		return PanoramaWorkloadNavigationPublication{}, err
	}
	view, err := manageablePanoramaView(ctx, tx, actor, viewID, true)
	if err != nil {
		return PanoramaWorkloadNavigationPublication{}, err
	}
	current, err := projectPanoramaViewDetail(ctx, tx, actor, view)
	if err != nil {
		return PanoramaWorkloadNavigationPublication{}, err
	}
	if current.Revision != input.Revision {
		return PanoramaWorkloadNavigationPublication{}, stalePanoramaViewRevision()
	}
	if input.Published {
		access, err := loadPanoramaViewAccessSettings(ctx, tx, actor.TenantID, view)
		if err != nil {
			return PanoramaWorkloadNavigationPublication{}, err
		}
		if !current.HasWorkloadTimelineDefaults || !panoramaWorkloadNavigationAccessEligible(access) {
			return PanoramaWorkloadNavigationPublication{}, conflict("panorama_workload_navigation_ineligible", "空间导航须使用已保存排期设置且全空间可见、仅空间管理员可编辑的共享视图")
		}
	}
	if current.WorkloadNavigationPublished == input.Published {
		return input, tx.Commit()
	}
	err = tx.QueryRowContext(ctx, `UPDATE panorama_views SET revision=revision+1,
		settings=CASE WHEN $5::boolean THEN jsonb_set(settings,'{workloadNavigationPublished}','true'::jsonb)
			ELSE settings-'workloadNavigationPublished' END
		WHERE (tenant_id,space_id,id,revision)=($1,$2,$3,$4) RETURNING revision`,
		actor.TenantID, view.SpaceID, view.ID, view.rowRevision, input.Published).Scan(&view.rowRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return PanoramaWorkloadNavigationPublication{}, stalePanoramaViewRevision()
	}
	if err != nil {
		return PanoramaWorkloadNavigationPublication{}, err
	}
	if err := s.appendPanoramaViewEvent(ctx, tx, actor, view, "space.panorama_view_updated"); err != nil {
		return PanoramaWorkloadNavigationPublication{}, err
	}
	view.WorkloadNavigationPublished = input.Published
	projected, err := projectPanoramaViewDetail(ctx, tx, actor, view)
	if err != nil {
		return PanoramaWorkloadNavigationPublication{}, err
	}
	return PanoramaWorkloadNavigationPublication{Revision: projected.Revision, Published: projected.WorkloadNavigationPublished}, tx.Commit()
}
