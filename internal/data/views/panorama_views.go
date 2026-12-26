package views

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"slices"
	"time"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
)

type panoramaViewSettingsData struct {
	DefaultBindings ColumnBindings `json:"defaultBindings,omitempty"`
	PanoramaViewInput
	ColumnKinds                 map[string]string `json:"columnKinds,omitempty"`
	WorkloadNavigationPublished bool              `json:"workloadNavigationPublished,omitempty"`
}

const panoramaViewRowColumnsSQL = `v.id, v.space_id, v.visibility, v.revision, v.active_generation, v.settings`

const panoramaViewGrantJoinSQL = ` LEFT JOIN LATERAL (
	SELECT candidate.role, candidate.is_direct
	FROM (
		SELECT grant_row.role, true AS is_direct FROM panorama_view_member_grants grant_row
		WHERE (grant_row.tenant_id,grant_row.view_id,grant_row.member_id) = (v.tenant_id,v.id,$2)
		UNION ALL
		SELECT group_grant.role, false FROM panorama_view_group_grants group_grant
		JOIN tenant_permission_groups g ON (g.tenant_id,g.id) = (group_grant.tenant_id,group_grant.group_id)
		JOIN tenant_permission_group_effective_members roster
			ON (roster.tenant_id,roster.group_id,roster.member_id) = (g.tenant_id,g.id,$2)
		WHERE (group_grant.tenant_id,group_grant.view_id) = (v.tenant_id,v.id)
		AND g.active AND permission_group_space_allows(g.tenant_id,g.space_id,NULL,v.space_id,$2)
	) candidate ORDER BY (candidate.role = 'collaborator') DESC, candidate.is_direct DESC LIMIT 1
) view_grant ON v.visibility = 'shared'`

const panoramaViewMemberJoinsSQL = `
	JOIN active_spaces s ON (s.tenant_id,s.id)=(v.tenant_id,v.space_id)
	JOIN space_effective_members m ON (m.tenant_id,m.space_id,m.member_id)=(v.tenant_id,v.space_id,$2)` +
	panoramaViewGrantJoinSQL

const panoramaViewVisibilitySQL = `v.deleted_at IS NULL AND ((v.visibility='private' AND v.created_by_member_id=$2)
	OR (v.visibility='shared' AND (m.role='admin' OR v.access_mode='space' OR view_grant.role IS NOT NULL)))`

const panoramaViewSelectSQL = `SELECT ` + panoramaViewRowColumnsSQL + `,
		CASE WHEN v.visibility = 'shared' THEN v.access_mode ELSE '' END,
		(v.visibility = 'private' OR m.role = 'admin' OR COALESCE(view_grant.role,'') = 'collaborator'),
		(v.visibility = 'private' OR m.role = 'admin'), (v.visibility = 'shared' AND m.role = 'admin'),
		COALESCE(view_grant.is_direct, false)
	FROM panorama_views v` + panoramaViewMemberJoinsSQL + `
	WHERE v.tenant_id = $1 AND ` + panoramaViewVisibilitySQL

const panoramaViewRecycleSelectSQL = `SELECT v.id,v.settings->>'name',v.visibility,v.revision,v.deleted_at,COALESCE(v.deleted_by_member_id,'')
	FROM panorama_views v WHERE (v.tenant_id,v.space_id)=($1,$2) AND v.deleted_at IS NOT NULL
	AND ((v.visibility='private' AND v.created_by_member_id=$3) OR (v.visibility='shared' AND $4::boolean))`

func panoramaViewMissing() error {
	return missing("panorama_view_not_found", "全景视图不存在或无法访问")
}

func stalePanoramaViewRevision() error {
	return conflict("stale_panorama_view_revision", "全景视图已变更，请刷新后再编辑")
}

func panoramaViewEditForbidden() error {
	return forbidden("space_admin_required", "需要空间管理员或全景视图协作者权限")
}

func invalidPanoramaWorkloadTimelineDefaults() error {
	return invalid("invalid_panorama_workload_defaults", "请选择有效且当前可访问的工作量时间表默认设置、规划团队和成员")
}

func panoramaWorkloadDefaultsUnavailable() error {
	return conflict("panorama_workload_defaults_unavailable", "当前视图未保存有效的人员排期默认设置")
}

func panoramaMemberReadScope(tx *sql.Tx, actor Actor) (authz.Context[sql.Tx], error) {
	if actor.IsApplication() {
		return authz.Context[sql.Tx]{}, applicationOperationForbidden()
	}
	if actor.Kind() != authz.Member {
		return authz.Context[sql.Tx]{}, panoramaViewMissing()
	}
	return authz.NewTenantContext(tx, actor.Subject, actor.TenantID(), "panorama_view.read")
}

func panoramaSpaceScope(tx *sql.Tx, actor Actor, spaceID, permissionID string) (authz.Context[sql.Tx], error) {
	if actor.IsApplication() {
		return authz.Context[sql.Tx]{}, applicationOperationForbidden()
	}
	if actor.Kind() != authz.Member {
		return authz.Context[sql.Tx]{}, missing("space_not_found", "空间不存在或无法访问")
	}
	return authz.NewSpaceContext(tx, actor.Subject, actor.TenantID(), spaceID, permissionID)
}

func panoramaSpaceAccess(ctx context.Context, tx *sql.Tx, actor Actor, spaceID, permissionID string, lock bool) (spaceSummary, error) {
	authorization, err := panoramaSpaceScope(tx, actor, spaceID, permissionID)
	if err != nil {
		return spaceSummary{}, err
	}
	return spaceAccess(ctx, authorization.Transaction(), actor, authorization.SpaceID(), lock)
}

func lockPanoramaTenant(ctx context.Context, tx *sql.Tx, actor Actor) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	return lockTenantDirectory(ctx, tx, actor.TenantID())
}

func panoramaViewSpaceWriteAccess(ctx context.Context, tx *sql.Tx, actor Actor, input PanoramaViewInput, lock bool) error {
	authorization, err := panoramaSpaceScope(tx, actor, input.SpaceID, "panorama_view.edit")
	if err != nil {
		return err
	}
	if input.Visibility == "shared" {
		_, err := requireSpaceAdmin(ctx, authorization.Transaction(), actor, authorization.SpaceID(), lock)
		return err
	}
	_, err = spaceAccess(ctx, authorization.Transaction(), actor, authorization.SpaceID(), lock)
	return err
}

func scanPanoramaView(row scanner) (PanoramaView, error) {
	var view PanoramaView
	var spaceID, visibility string
	var settings []byte
	if err := row.Scan(&view.ID, &spaceID, &visibility, &view.RowRevision, &view.ActiveGeneration, &settings, &view.AccessMode,
		&view.CanEdit, &view.CanDelete, &view.CanManageAccess, &view.MemberGrantDirect); err != nil {
		return PanoramaView{}, err
	}
	var stored panoramaViewSettingsData
	if err := json.Unmarshal(settings, &stored); err != nil {
		return PanoramaView{}, err
	}
	view.PanoramaViewInput, view.ColumnKinds = stored.PanoramaViewInput, stored.ColumnKinds
	if view.DefaultOperations != nil {
		view.DefaultOperations.Bindings = stored.DefaultBindings
	}
	view.SpaceID, view.Visibility = spaceID, visibility
	view.Access, view.Records = nil, nil
	view.HasWorkloadTimelineDefaults = view.WorkloadTimelineDefaults != nil
	view.WorkloadNavigationPublished = stored.WorkloadNavigationPublished
	return view, nil
}

// FindPanoramaMetricCommandSourceTx loads the authorized panorama definition and
// its exact row revision for metric-chart source locking.
func FindPanoramaMetricCommandSourceTx(ctx context.Context, tx *sql.Tx, actor Actor, viewID string) (PanoramaView, error) {
	return findPanoramaView(ctx, tx, actor, viewID)
}

func findPanoramaView(ctx context.Context, tx *sql.Tx, actor Actor, viewID string) (PanoramaView, error) {
	authorization, err := panoramaMemberReadScope(tx, actor)
	if err != nil {
		return PanoramaView{}, err
	}
	view, err := scanPanoramaView(authorization.Transaction().QueryRowContext(ctx, panoramaViewSelectSQL+` AND v.id = $3`,
		authorization.TenantID(), authorization.Subject().MemberID(), viewID))
	if errors.Is(err, sql.ErrNoRows) {
		err = panoramaViewMissing()
	}
	return view, err
}

func loadEditablePanoramaView(ctx context.Context, tx *sql.Tx, actor Actor, viewID string) (PanoramaView, error) {
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaView{}, err
	}
	if !view.CanEdit {
		return PanoramaView{}, panoramaViewEditForbidden()
	}
	return view, nil
}

func marshalPanoramaViewSettings(input PanoramaViewInput, kinds map[string]string, workloadNavigationPublished bool) ([]byte, error) {
	input.Access, input.Records = nil, nil
	var bindings ColumnBindings
	if input.DefaultOperations != nil {
		bindings = input.DefaultOperations.Bindings
	}
	return json.Marshal(panoramaViewSettingsData{
		DefaultBindings:   bindings,
		PanoramaViewInput: input, ColumnKinds: kinds, WorkloadNavigationPublished: workloadNavigationPublished,
	})
}

func (s *Service) appendPanoramaViewEvent(ctx context.Context, tx *sql.Tx, actor Actor, view PanoramaView, eventType string) error {
	if view.Visibility != "shared" {
		return nil
	}
	data := map[string]any{"viewId": view.ID}
	return s.appendSpaceEvent(ctx, tx, actor, view.SpaceID, eventType, "panorama_view", view.ID, view.Name, 0, data, data)
}

func (s *Service) PanoramaViews(ctx context.Context, actor Actor) ([]PanoramaView, error) {
	return readValue(ctx, s, func(tx *sql.Tx) ([]PanoramaView, error) {
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return nil, err
		}
		authorization, err := panoramaMemberReadScope(tx, actor)
		if err != nil {
			return nil, err
		}
		rows, err := authorization.Transaction().QueryContext(ctx, panoramaViewSelectSQL+` ORDER BY v.settings->>'name', v.id`,
			authorization.TenantID(), authorization.Subject().MemberID())
		views, err := scanRows(rows, err, scanPanoramaView)
		if err != nil {
			return nil, err
		}
		for i := range views {
			visible, err := s.collaborators.PanoramaViews.ProjectDetail(ctx, tx, actor, views[i])
			if err != nil {
				return nil, err
			}
			views[i] = s.collaborators.PanoramaViews.Summarize(visible)
		}
		return views, nil
	})
}

func (s *Service) PanoramaView(ctx context.Context, actor Actor, viewID string) (PanoramaView, error) {
	return readValue(ctx, s, func(tx *sql.Tx) (PanoramaView, error) {
		view, err := findPanoramaView(ctx, tx, actor, viewID)
		if err != nil {
			return PanoramaView{}, err
		}
		return s.collaborators.PanoramaViews.ProjectDetail(ctx, tx, actor, view)
	})
}

func (s *Service) CreatePanoramaView(ctx context.Context, actor Actor, input PanoramaViewInput) (PanoramaView, error) {
	if err := normalizePanoramaViewScope(&input); err != nil {
		return PanoramaView{}, err
	}
	input, err := s.collaborators.PanoramaViews.NormalizeCreate(input)
	if err != nil {
		return PanoramaView{}, err
	}
	access, err := initialPanoramaViewAccess(input)
	if err != nil {
		return PanoramaView{}, err
	}
	seed, err := panoramaViewMembershipSeed(input)
	if err != nil {
		return PanoramaView{}, err
	}
	input.Access, input.Records = nil, nil
	return writeValue(ctx, s, func(tx *sql.Tx) (PanoramaView, error) {
		if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
			return PanoramaView{}, err
		}
		if err := panoramaViewSpaceWriteAccess(ctx, tx, actor, input, false); err != nil {
			return PanoramaView{}, err
		}
		workloadTeams, err := s.collaborators.PanoramaViews.LockWorkloadDefaultTeams(ctx, tx, actor, input.SpaceID, input.WorkloadTimelineDefaults)
		if err != nil {
			return PanoramaView{}, err
		}
		if !workloadTeams {
			return PanoramaView{}, invalidPanoramaWorkloadTimelineDefaults()
		}
		if err := s.collaborators.PanoramaViews.LockProjectsForWrite(ctx, tx, actor, nil, input.Sources); err != nil {
			return PanoramaView{}, err
		}
		if err := panoramaViewSpaceWriteAccess(ctx, tx, actor, input, true); err != nil {
			return PanoramaView{}, err
		}
		if err := s.collaborators.PanoramaViews.LockSourceGroupsForWrite(ctx, tx, actor, nil, input.Sources); err != nil {
			return PanoramaView{}, err
		}
		kinds, err := s.collaborators.PanoramaViews.ValidateSourcesForWrite(ctx, tx, actor, input)
		if err != nil {
			return PanoramaView{}, err
		}
		if err := s.collaborators.PanoramaViews.CheckViewRecords(ctx, tx, actor, input.Sources, nil, seed, true); err != nil {
			return PanoramaView{}, err
		}
		id, err := newSystemID()
		if err != nil {
			return PanoramaView{}, err
		}
		view := PanoramaView{
			PanoramaViewInput: input,
			ID:                id,
			RowRevision:       1,
			ActiveGeneration:  1,
			CanEdit:           true,
			CanDelete:         true,
			ColumnKinds:       kinds,
		}
		if view.Visibility == "shared" {
			view.AccessMode, view.CanManageAccess = access.Mode, true
		}
		if view.DefaultOperations != nil && !view.DefaultOperations.Active() {
			view.DefaultOperations = nil
		}
		checked, err := s.collaborators.PanoramaViews.ProjectDetail(ctx, tx, actor, view)
		if err != nil {
			return PanoramaView{}, err
		}
		if view.DefaultOperations != nil && checked.DefaultOperations == nil {
			return PanoramaView{}, invalid("invalid_panorama_view_defaults", "默认筛选、排序或分组须使用当前可用的聚合列和匹配的比较值")
		}
		if view.WorkloadTimelineDefaults != nil && checked.WorkloadTimelineDefaults == nil {
			return PanoramaView{}, invalidPanoramaWorkloadTimelineDefaults()
		}
		if view.DefaultOperations != nil {
			if err := s.collaborators.PanoramaViews.BindDefaults(ctx, tx, actor, &view, false); err != nil {
				return PanoramaView{}, err
			}
		}
		data, err := marshalPanoramaViewSettings(view.PanoramaViewInput, kinds, false)
		if err != nil {
			return PanoramaView{}, err
		}
		if len(data) > maxProjectDefinitionBytes {
			return PanoramaView{}, invalid("panorama_view_limit", "全景视图配置最多 1 MiB")
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO panorama_views (tenant_id, space_id, id, created_by_member_id, visibility, revision, settings, access_mode)
			VALUES ($1,$2,$3,$4,$5,1,$6,$7)`, actor.TenantID(), view.SpaceID, view.ID, actor.MemberID(), view.Visibility, string(data), access.Mode); err != nil {
			return PanoramaView{}, err
		}
		if err := replacePanoramaViewGrants(ctx, tx, actor.TenantID(), view, ViewAccessSettings{}, access); err != nil {
			return PanoramaView{}, err
		}
		if _, err := insertPanoramaViewRecords(ctx, tx, actor.TenantID(), view.ID, seed); err != nil {
			return PanoramaView{}, err
		}
		if err := s.writeCatalogSearchTitle(ctx, tx, actor.TenantID(), "", "view", view.ID, view.Name); err != nil {
			return PanoramaView{}, err
		}
		if err := s.appendPanoramaViewEvent(ctx, tx, actor, view, "space.panorama_view_created"); err != nil {
			return PanoramaView{}, err
		}
		return s.collaborators.PanoramaViews.ProjectDetail(ctx, tx, actor, view)
	})
}

func (s *Service) UpdatePanoramaView(ctx context.Context, actor Actor, viewID string, input PanoramaViewEditInput) (PanoramaView, error) {
	if !configIdentifier.MatchString(viewID) {
		return PanoramaView{}, invalid("invalid_panorama_view", "请选择有效的全景视图")
	}
	edit, err := s.collaborators.PanoramaViews.NormalizeEdit(input)
	if err != nil {
		return PanoramaView{}, err
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (PanoramaView, error) {
		if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
			return PanoramaView{}, err
		}
		before, err := loadEditablePanoramaView(ctx, tx, actor, viewID)
		if err != nil {
			return PanoramaView{}, err
		}
		if edit.WorkloadTimelineDefaults != nil {
			visible, err := s.collaborators.PanoramaViews.ProjectDetail(ctx, tx, actor, before)
			if err != nil {
				return PanoramaView{}, err
			}
			teams := slices.Clone(edit.WorkloadTimelineDefaults.TeamIDs)
			if visible.WorkloadTimelineDefaults != nil {
				teams = append(teams, visible.WorkloadTimelineDefaults.TeamIDs...)
			}
			slices.Sort(teams)
			valid, err := s.collaborators.PanoramaViews.LockWorkloadDefaultTeams(ctx, tx, actor, before.SpaceID,
				&PanoramaWorkloadTimelineDefaults{TeamIDs: slices.Compact(teams)})
			if err != nil {
				return PanoramaView{}, err
			}
			if !valid {
				return PanoramaView{}, invalidPanoramaWorkloadTimelineDefaults()
			}
		}
		visibleSources, err := s.collaborators.PanoramaViews.VisibleSourcesBeforeLock(ctx, tx, actor, before)
		if err != nil {
			return PanoramaView{}, err
		}
		var submitted []PanoramaViewSource
		if edit.Sources != nil {
			submitted = *edit.Sources
		}
		if err := s.collaborators.PanoramaViews.LockProjectsForWrite(ctx, tx, actor, visibleSources, submitted); err != nil {
			return PanoramaView{}, err
		}
		if _, err := panoramaSpaceAccess(ctx, tx, actor, before.SpaceID, "panorama_view.edit", true); err != nil {
			return PanoramaView{}, err
		}
		before, err = loadEditablePanoramaView(ctx, tx, actor, viewID)
		if err != nil {
			return PanoramaView{}, err
		}
		if err := lockPanoramaGroupCollaborator(ctx, tx, actor, before); err != nil {
			return PanoramaView{}, err
		}
		if err := s.collaborators.PanoramaViews.LockSourceGroupsForWrite(ctx, tx, actor, visibleSources, submitted); err != nil {
			return PanoramaView{}, err
		}
		current, err := s.collaborators.PanoramaViews.ProjectDetail(ctx, tx, actor, before)
		if err != nil {
			return PanoramaView{}, err
		}
		if current.Revision != edit.Revision {
			return PanoramaView{}, stalePanoramaViewRevision()
		}
		locked := make(map[[2]string]bool, len(visibleSources)+len(submitted))
		for _, source := range visibleSources {
			locked[[2]string{source.ProjectID, source.TypeID}] = true
		}
		for _, source := range submitted {
			locked[[2]string{source.ProjectID, source.TypeID}] = true
		}
		for _, source := range current.Sources {
			if !locked[[2]string{source.ProjectID, source.TypeID}] {
				return PanoramaView{}, stalePanoramaViewRevision()
			}
		}
		next := before
		if edit.Name != nil {
			next.Name = *edit.Name
		}
		if edit.Sort != nil {
			next.Sort = *edit.Sort
		}
		if edit.Sources != nil || edit.Columns != nil {
			next, err = s.collaborators.PanoramaViews.ApplySourceAndColumnEdit(ctx, tx, actor, next, current, edit)
			if err != nil {
				return PanoramaView{}, err
			}
		}
		if err := s.applyPanoramaDefaultsEdit(ctx, tx, actor, &next, current, edit); err != nil {
			return PanoramaView{}, err
		}
		data, err := marshalPanoramaViewSettings(next.PanoramaViewInput, next.ColumnKinds, next.WorkloadNavigationPublished)
		if err != nil {
			return PanoramaView{}, err
		}
		if len(data) > maxProjectDefinitionBytes {
			return PanoramaView{}, invalid("panorama_view_limit", "全景视图配置最多 1 MiB")
		}
		previous, err := marshalPanoramaViewSettings(before.PanoramaViewInput, before.ColumnKinds, before.WorkloadNavigationPublished)
		if err != nil {
			return PanoramaView{}, err
		}
		if bytes.Equal(previous, data) {
			return current, nil
		}
		err = tx.QueryRowContext(ctx, `UPDATE panorama_views SET settings=$5,revision=revision+1,
			search_metadata_changed_at=CASE WHEN settings->>'name' IS DISTINCT FROM $5::jsonb->>'name'
				THEN `+searchMetadataChangeClockSQL+` ELSE search_metadata_changed_at END
			WHERE (tenant_id,space_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NULL RETURNING revision`,
			actor.TenantID(), before.SpaceID, before.ID, before.RowRevision, string(data)).Scan(&next.RowRevision)
		if errors.Is(err, sql.ErrNoRows) {
			return PanoramaView{}, stalePanoramaViewRevision()
		}
		if err != nil {
			return PanoramaView{}, err
		}
		if edit.Sources != nil && next.Scope == viewScopeFixed {
			if err := prunePanoramaViewRecords(ctx, tx, actor.TenantID(), before, next.Sources); err != nil {
				return PanoramaView{}, err
			}
		}
		if next.Name != before.Name {
			if err := s.writeCatalogSearchTitle(ctx, tx, actor.TenantID(), "", "view", next.ID, next.Name); err != nil {
				return PanoramaView{}, err
			}
		}
		if err := s.appendPanoramaViewEvent(ctx, tx, actor, next, "space.panorama_view_updated"); err != nil {
			return PanoramaView{}, err
		}
		return s.collaborators.PanoramaViews.ProjectDetail(ctx, tx, actor, next)
	})
}

func (s *Service) applyPanoramaDefaultsEdit(ctx context.Context, tx *sql.Tx, actor Actor, next *PanoramaView, visible PanoramaView, edit PanoramaViewEditInput) error {
	complete := next.Visibility == "private" || next.CanManageAccess
	old := next.DefaultOperations
	if edit.DefaultOperations != nil {
		if !complete && visible.DefaultOperations == nil {
			return panoramaViewEditForbidden()
		}
		next.DefaultOperations = nil
		if edit.DefaultOperations.Active() {
			next.DefaultOperations = edit.DefaultOperations
			if old != nil {
				next.DefaultOperations.Bindings = old.Bindings
			}
		}
	}
	if next.DefaultOperations != nil && (next.DefaultOperations != old || edit.Columns != nil) {
		if err := s.collaborators.PanoramaViews.BindDefaults(ctx, tx, actor, next, edit.RebindFields); err != nil {
			return err
		}
	}
	if edit.WorkloadTimelineDefaults != nil {
		if !complete && visible.WorkloadTimelineDefaults == nil {
			return panoramaViewEditForbidden()
		}
		defaults, err := s.collaborators.PanoramaViews.NormalizeWorkloadDefault(edit.WorkloadTimelineDefaults)
		if err != nil {
			return err
		}
		next.WorkloadTimelineDefaults = defaults
		if defaults == nil {
			next.WorkloadNavigationPublished = false
		}
	}
	if edit.DefaultOperations == nil && edit.WorkloadTimelineDefaults == nil {
		return nil
	}
	scoped, err := s.collaborators.PanoramaViews.ProjectDetail(ctx, tx, actor, *next)
	if err != nil {
		return err
	}
	if edit.DefaultOperations != nil && next.DefaultOperations != nil && scoped.DefaultOperations == nil {
		return invalid("invalid_panorama_view_defaults", "默认筛选、排序或分组须使用当前可用的聚合列和匹配的比较值")
	}
	if edit.WorkloadTimelineDefaults != nil && next.WorkloadTimelineDefaults != nil && scoped.WorkloadTimelineDefaults == nil {
		return invalidPanoramaWorkloadTimelineDefaults()
	}
	return nil
}

func (s *Service) DeletePanoramaView(ctx context.Context, actor Actor, viewID string, revision PanoramaSettingsRevision) error {
	if !configIdentifier.MatchString(viewID) || !ValidPanoramaSettingsRevision(revision) {
		return invalid("invalid_panorama_view_revision", "请选择有效的全景视图和当前修订号")
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
			return err
		}
		view, err := findPanoramaView(ctx, tx, actor, viewID)
		if err != nil {
			return err
		}
		if !view.CanDelete {
			return forbidden("space_admin_required", "需要空间管理员权限")
		}
		if err := panoramaViewSpaceWriteAccess(ctx, tx, actor, view.PanoramaViewInput, true); err != nil {
			return err
		}
		view, err = findPanoramaView(ctx, tx, actor, viewID)
		if err != nil {
			return err
		}
		if !view.CanDelete {
			return forbidden("space_admin_required", "需要空间管理员权限")
		}
		visible, err := s.collaborators.PanoramaViews.ProjectDetail(ctx, tx, actor, view)
		if err != nil {
			return err
		}
		if visible.Revision != revision {
			return stalePanoramaViewRevision()
		}
		err = tx.QueryRowContext(ctx, `UPDATE panorama_views SET deleted_at=clock_timestamp(),deleted_by_member_id=$5,revision=revision+1,
			search_metadata_changed_at=`+searchMetadataChangeClockSQL+`
			WHERE (tenant_id,space_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NULL RETURNING revision`,
			actor.TenantID(), view.SpaceID, view.ID, view.RowRevision, actor.MemberID()).Scan(&view.RowRevision)
		if errors.Is(err, sql.ErrNoRows) {
			return stalePanoramaViewRevision()
		}
		if err != nil {
			return err
		}
		if err := s.writeCatalogSearchTitle(ctx, tx, actor.TenantID(), "", "view", view.ID, ""); err != nil {
			return err
		}
		return s.appendPanoramaViewEvent(ctx, tx, actor, view, "space.panorama_view_deleted")
	})
}

type deletedPanoramaView struct {
	PanoramaViewRecycleBinEntry
	rowRevision int64
}

func scanDeletedPanoramaView(row scanner, actor Actor, spaceID string) (deletedPanoramaView, error) {
	var entry deletedPanoramaView
	if err := row.Scan(&entry.ID, &entry.Name, &entry.Visibility, &entry.rowRevision, &entry.DeletedAt, &entry.DeletedByMemberID); err != nil {
		return deletedPanoramaView{}, err
	}
	entry.DeletedAt = entry.DeletedAt.UTC()
	identity, err := json.Marshal([]string{"deleted-panorama-view", actor.TenantID(), actor.MemberID(),
		spaceID, entry.ID, entry.DeletedAt.Format(time.RFC3339Nano)})
	if err != nil {
		return deletedPanoramaView{}, err
	}
	digest := sha256.Sum256(identity)
	entry.Revision = PanoramaRecycleRevision(hex.EncodeToString(digest[:]))
	return entry, nil
}

func (s *Service) PanoramaViewRecycleBin(ctx context.Context, actor Actor, spaceID string, input RecordPageQuery) (PanoramaViewRecycleBinPage, error) {
	if actor.IsApplication() {
		return PanoramaViewRecycleBinPage{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(spaceID) {
		return PanoramaViewRecycleBinPage{}, invalid("invalid_view_recycle_bin", "请选择有效的回收站空间")
	}
	limit, position, err := recycleBinPagination(input, actor, "panorama_view", spaceID)
	if err != nil {
		return PanoramaViewRecycleBinPage{}, err
	}
	return readValue(ctx, s, func(tx *sql.Tx) (PanoramaViewRecycleBinPage, error) {
		space, err := panoramaSpaceAccess(ctx, tx, actor, spaceID, "panorama_view.read_deleted", false)
		if err != nil {
			return PanoramaViewRecycleBinPage{}, err
		}
		rows, err := tx.QueryContext(ctx, panoramaViewRecycleSelectSQL+`
			AND ($5::timestamptz IS NULL OR (v.deleted_at,v.id)<($5::timestamptz,$6::text))
			ORDER BY v.deleted_at DESC,v.id DESC LIMIT $7`,
			actor.TenantID(), spaceID, actor.MemberID(), space.Role == "admin", position.DeletedAt, position.ID, limit+1)
		items, err := scanRows(rows, err, func(row scanner) (PanoramaViewRecycleBinEntry, error) {
			entry, err := scanDeletedPanoramaView(row, actor, spaceID)
			return entry.PanoramaViewRecycleBinEntry, err
		})
		if err != nil {
			return PanoramaViewRecycleBinPage{}, err
		}
		page := PanoramaViewRecycleBinPage{Items: sliceOrEmpty(items)}
		if len(items) > limit {
			page.Items = items[:limit]
			last := page.Items[limit-1]
			page.NextCursor, err = recycleBinCursor(position.Scope, last.ID, last.DeletedAt)
			if err != nil {
				return PanoramaViewRecycleBinPage{}, err
			}
		}
		return page, nil
	})
}

func (s *Service) RestorePanoramaViewFromRecycleBin(ctx context.Context, actor Actor, spaceID, viewID string, revision PanoramaRecycleRevision) (PanoramaView, error) {
	if actor.IsApplication() {
		return PanoramaView{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(spaceID) || !configIdentifier.MatchString(viewID) || !ValidPanoramaRecycleRevision(revision) {
		return PanoramaView{}, invalid("invalid_panorama_view_revision", "请选择有效的空间、全景视图和回收站修订号")
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (PanoramaView, error) {
		if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
			return PanoramaView{}, err
		}
		space, err := panoramaSpaceAccess(ctx, tx, actor, spaceID, "panorama_view.restore", true)
		if err != nil {
			return PanoramaView{}, err
		}
		entry, err := scanDeletedPanoramaView(tx.QueryRowContext(ctx, panoramaViewRecycleSelectSQL+` AND v.id=$5`,
			actor.TenantID(), spaceID, actor.MemberID(), space.Role == "admin", viewID), actor, spaceID)
		if errors.Is(err, sql.ErrNoRows) {
			return PanoramaView{}, panoramaViewMissing()
		}
		if err != nil {
			return PanoramaView{}, err
		}
		if entry.Revision != revision {
			return PanoramaView{}, stalePanoramaViewRevision()
		}
		err = tx.QueryRowContext(ctx, `UPDATE panorama_views
			SET deleted_at=NULL,deleted_by_member_id=NULL,revision=revision+1,active_generation=active_generation+1,
				search_metadata_changed_at=`+searchMetadataChangeClockSQL+`
			WHERE (tenant_id,space_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NOT NULL RETURNING revision`,
			actor.TenantID(), spaceID, viewID, entry.rowRevision).Scan(&entry.rowRevision)
		if errors.Is(err, sql.ErrNoRows) {
			return PanoramaView{}, stalePanoramaViewRevision()
		}
		if err != nil {
			return PanoramaView{}, err
		}
		if err := s.writeCatalogSearchTitle(ctx, tx, actor.TenantID(), "", "view", entry.ID, entry.Name); err != nil {
			return PanoramaView{}, err
		}
		restored, err := findPanoramaView(ctx, tx, actor, entry.ID)
		if err != nil {
			return PanoramaView{}, err
		}
		if err := s.appendPanoramaViewEvent(ctx, tx, actor, restored, "space.panorama_view_restored"); err != nil {
			return PanoramaView{}, err
		}
		return s.collaborators.PanoramaViews.ProjectDetail(ctx, tx, actor, restored)
	})
}
