package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"

	"github.com/google/uuid"
)

type PanoramaViewSource struct {
	ProjectID string             `json:"projectId"`
	TypeID    string             `json:"typeId"`
	Filter    *RecordQueryFilter `json:"filter,omitempty"`
}

type PanoramaViewColumnMapping struct {
	ProjectID string `json:"projectId"`
	TypeID    string `json:"typeId"`
	FieldID   string `json:"fieldId"`
}

type PanoramaViewColumn struct {
	ID             string                      `json:"id"`
	Name           string                      `json:"name"`
	Mappings       []PanoramaViewColumnMapping `json:"mappings,omitempty"`
	OperationsKind string                      `json:"operationsKind,omitempty"`
}

type PanoramaViewInput struct {
	Name                     string                            `json:"name"`
	SpaceID                  string                            `json:"spaceId"`
	Visibility               string                            `json:"visibility"`
	Scope                    string                            `json:"scope,omitempty"`
	Sort                     string                            `json:"sort"`
	Sources                  []PanoramaViewSource              `json:"sources,omitempty"`
	Columns                  []PanoramaViewColumn              `json:"columns,omitempty"`
	Revision                 int64                             `json:"revision,omitempty"`
	RemoveUnavailableSources bool                              `json:"removeUnavailableSources,omitempty"`
	DefaultOperations        *PanoramaViewOperations           `json:"defaultOperations,omitempty"`
	WorkloadTimelineDefaults *PanoramaWorkloadTimelineDefaults `json:"workloadTimelineDefaults,omitempty"`
	Access                   *ViewAccessSettings               `json:"access,omitempty"`
	Records                  *[]PanoramaViewRecordRef          `json:"records,omitempty"`
}

type PanoramaView struct {
	PanoramaViewInput
	ID                                  string `json:"id"`
	AccessMode                          string `json:"accessMode,omitempty"`
	CanEdit                             bool   `json:"canEdit"`
	CanDelete                           bool   `json:"canDelete"`
	CanManageAccess                     bool   `json:"canManageAccess"`
	UnavailableSources                  int    `json:"unavailableSources,omitempty"`
	DefaultOperationsUnavailable        bool   `json:"defaultOperationsUnavailable,omitempty"`
	HasWorkloadTimelineDefaults         bool   `json:"hasWorkloadTimelineDefaults,omitempty"`
	WorkloadTimelineDefaultsUnavailable bool   `json:"workloadTimelineDefaultsUnavailable,omitempty"`
	WorkloadNavigationPublished         bool   `json:"workloadNavigationPublished,omitempty"`
	columnKinds                         map[string]string
	memberGrantDirect                   bool
}

type panoramaViewSettingsData struct {
	PanoramaViewInput
	ColumnKinds                 map[string]string `json:"columnKinds,omitempty"`
	WorkloadNavigationPublished bool              `json:"workloadNavigationPublished,omitempty"`
}

var panoramaViewSelect = `SELECT v.id, v.space_id, v.visibility, v.revision, v.settings,
		CASE WHEN v.visibility = 'shared' THEN v.access_mode ELSE '' END,
		(v.visibility = 'private' OR m.role = 'admin' OR COALESCE(view_grant.role,'') = 'collaborator'),
		(v.visibility = 'private' OR m.role = 'admin'), (v.visibility = 'shared' AND m.role = 'admin'),
		COALESCE(view_grant.is_direct, false)
	FROM panorama_views v` + panoramaViewMemberJoinsSQL("$2") + `
	WHERE v.tenant_id = $1 AND ` + panoramaViewVisibilitySQL("$2")

func panoramaViewMemberJoinsSQL(memberExpression string) string {
	return `
	JOIN active_spaces s ON (s.tenant_id,s.id)=(v.tenant_id,v.space_id)
	JOIN space_effective_members m ON (m.tenant_id,m.space_id,m.member_id)=(v.tenant_id,v.space_id,` + memberExpression + `)` +
		panoramaViewGrantJoinSQL(memberExpression)
}

func panoramaViewVisibilitySQL(memberExpression string) string {
	return `v.deleted_at IS NULL AND ((v.visibility='private' AND v.created_by_member_id=` + memberExpression + `)
		OR (v.visibility='shared' AND (m.role='admin' OR v.access_mode='space' OR view_grant.role IS NOT NULL)))`
}

func scanPanoramaView(row scanner) (PanoramaView, error) {
	var view PanoramaView
	var spaceID, visibility string
	var revision int64
	var settings []byte
	if err := row.Scan(&view.ID, &spaceID, &visibility, &revision, &settings, &view.AccessMode,
		&view.CanEdit, &view.CanDelete, &view.CanManageAccess, &view.memberGrantDirect); err != nil {
		return PanoramaView{}, err
	}
	var stored panoramaViewSettingsData
	if err := json.Unmarshal(settings, &stored); err != nil {
		return PanoramaView{}, err
	}
	view.PanoramaViewInput, view.columnKinds = stored.PanoramaViewInput, stored.ColumnKinds
	view.SpaceID, view.Visibility, view.Revision = spaceID, visibility, revision
	view.Access, view.Records = nil, nil
	view.HasWorkloadTimelineDefaults = view.WorkloadTimelineDefaults != nil
	view.WorkloadNavigationPublished = stored.WorkloadNavigationPublished
	return view, nil
}

// Query callers receive the authorized raw definition inside their own read snapshot.
func findPanoramaView(ctx context.Context, tx *sql.Tx, actor Principal, viewID string) (PanoramaView, error) {
	if actor.IsApplication() {
		return PanoramaView{}, applicationOperationForbidden()
	}
	view, err := scanPanoramaView(tx.QueryRowContext(ctx, panoramaViewSelect+" AND v.id = $3",
		actor.TenantID, actor.MemberID, viewID))
	if errors.Is(err, sql.ErrNoRows) {
		err = missing("panorama_view_not_found", "全景视图不存在或无法访问")
	}
	return view, err
}

func (s *Store) PanoramaViews(ctx context.Context, actor Principal) ([]PanoramaView, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return nil, err
	}
	views, err := queryRows(ctx, tx, scanPanoramaView, panoramaViewSelect+" ORDER BY v.settings->>'name', v.id", actor.TenantID, actor.MemberID)
	if err != nil {
		return nil, err
	}
	for i := range views {
		views[i] = summarizePanoramaView(views[i])
	}
	return views, tx.Commit()
}

func (s *Store) PanoramaView(ctx context.Context, actor Principal, viewID string) (PanoramaView, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PanoramaView{}, err
	}
	defer tx.Rollback()
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaView{}, err
	}
	visible, err := projectPanoramaViewDetail(ctx, tx, actor, view)
	if err != nil {
		return PanoramaView{}, err
	}
	return visible, tx.Commit()
}

func projectPanoramaViewDetail(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView) (PanoramaView, error) {
	visible, err := projectPanoramaView(ctx, tx, actor, view)
	if err != nil {
		return PanoramaView{}, err
	}
	defaults := view.WorkloadTimelineDefaults
	checkingWorkloadSources := defaults != nil && (len(defaults.MemberIDs) != 0 || len(defaults.NodeFilters) != 0)
	var projectIDs []string
	var readable []PanoramaViewSource
	if len(visible.Columns) > 0 || view.DefaultOperations != nil || checkingWorkloadSources {
		sources, err := loadPanoramaQuerySources(ctx, tx, actor, view, false)
		if err != nil {
			return PanoramaView{}, err
		}
		kinds := panoramaOperationKinds(view, sources)
		for i := range visible.Columns {
			visible.Columns[i].OperationsKind = kinds[visible.Columns[i].ID]
		}
		if checkingWorkloadSources {
			for _, source := range sources {
				projectIDs = append(projectIDs, source.access.projectID)
				readable = append(readable, source.source)
			}
		}
		if view.DefaultOperations != nil {
			visible.DefaultOperations = nil
			if validPanoramaDefaultOperations(*view.DefaultOperations, kinds) {
				visible.DefaultOperations = view.DefaultOperations
			} else {
				visible.DefaultOperationsUnavailable = true
			}
		}
	}
	if defaults != nil {
		available := validatePanoramaWorkloadTimelineNodeFilterSources(defaults.NodeFilters, readable)
		if available {
			available, err = panoramaWorkloadTimelineDefaultsAvailable(ctx, tx, actor, view.SpaceID, projectIDs, *defaults)
			if err != nil {
				return PanoramaView{}, err
			}
		}
		visible = projectPanoramaWorkloadTimelineDefaults(visible, defaults, available)
	}
	return visible, nil
}

func (s *Store) CreatePanoramaView(ctx context.Context, actor Principal, input PanoramaViewInput) (PanoramaView, error) {
	if input.Revision != 0 || input.RemoveUnavailableSources {
		return PanoramaView{}, invalid("invalid_panorama_view_revision", "新建全景视图时请省略修订号与移除选项")
	}
	return s.savePanoramaView(ctx, actor, "", input)
}

func (s *Store) UpdatePanoramaView(ctx context.Context, actor Principal, viewID string, input PanoramaViewInput) (PanoramaView, error) {
	if !configIdentifier.MatchString(viewID) || input.Revision < 1 {
		return PanoramaView{}, invalid("invalid_panorama_view_revision", "请选择有效的全景视图和当前修订号")
	}
	if input.Access != nil {
		return PanoramaView{}, invalidViewAccess("请通过全景视图权限接口修改授权")
	}
	if input.Records != nil {
		return PanoramaView{}, invalidPanoramaViewMembership()
	}
	return s.savePanoramaView(ctx, actor, viewID, input)
}

func (s *Store) savePanoramaView(ctx context.Context, actor Principal, viewID string, input PanoramaViewInput) (PanoramaView, error) {
	scopeSpecified := input.Scope != ""
	workloadDefaultsSpecified := input.WorkloadTimelineDefaults != nil
	if err := normalizePanoramaViewScope(&input); err != nil {
		return PanoramaView{}, err
	}
	input, err := normalizePanoramaView(input)
	if err != nil {
		return PanoramaView{}, err
	}
	var access ViewAccessSettings
	var seed []PanoramaViewRecordRef
	if viewID == "" {
		access, err = initialPanoramaViewAccess(input)
		if err != nil {
			return PanoramaView{}, err
		}
		seed, err = panoramaViewMembershipSeed(input)
		if err != nil {
			return PanoramaView{}, err
		}
		input.Access, input.Records = nil, nil
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PanoramaView{}, err
	}
	defer tx.Rollback()
	if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
		return PanoramaView{}, err
	}
	var before PanoramaView
	if viewID != "" {
		before, err = panoramaViewForUpdate(ctx, tx, actor, viewID, input)
		if err != nil {
			return PanoramaView{}, err
		}
		if scopeSpecified && input.Scope != before.Scope {
			return PanoramaView{}, conflict("immutable_panorama_view_scope", "不能修改已保存全景视图的范围方式，请另存为新视图")
		}
		input.Scope = before.Scope
	} else if err := panoramaViewSpaceWriteAccess(ctx, tx, actor, input, false); err != nil {
		return PanoramaView{}, err
	}
	if !workloadDefaultsSpecified {
		input.WorkloadTimelineDefaults = before.WorkloadTimelineDefaults
	}
	// Team updates lock the team before writing its space links. Take the
	// same order and recheck the view revision after acquiring its space lock.
	workloadDefaultsAvailable, err := lockPanoramaWorkloadDefaultTeams(ctx, tx, actor, input.SpaceID, input.WorkloadTimelineDefaults)
	if err != nil {
		return PanoramaView{}, err
	}
	if workloadDefaultsSpecified && !workloadDefaultsAvailable {
		return PanoramaView{}, invalidPanoramaWorkloadTimelineDefaults()
	}
	// Omitted sources can affect replacement authorization as well. Lock the
	// union before the home space, then recheck the revision under the home lock.
	if err := lockPanoramaProjectsForWrite(ctx, tx, actor, before.Sources, input.Sources); err != nil {
		return PanoramaView{}, err
	}
	if viewID != "" {
		if _, err := spaceAccess(ctx, tx, actor, input.SpaceID, true); err != nil {
			return PanoramaView{}, err
		}
		before, err = panoramaViewForUpdate(ctx, tx, actor, viewID, input)
		if err != nil {
			return PanoramaView{}, err
		}
		if err := lockPanoramaGroupCollaborator(ctx, tx, actor, before); err != nil {
			return PanoramaView{}, err
		}
	} else if err := panoramaViewSpaceWriteAccess(ctx, tx, actor, input, true); err != nil {
		return PanoramaView{}, err
	}
	if err := lockPanoramaSourceGroupsForWrite(ctx, tx, actor, before.Sources, input.Sources); err != nil {
		return PanoramaView{}, err
	}
	kinds, err := validatePanoramaSourcesForWrite(ctx, tx, actor, input)
	if err != nil {
		return PanoramaView{}, err
	}
	if err := checkPanoramaViewRecords(ctx, tx, actor, input.Sources, nil, seed, true); err != nil {
		return PanoramaView{}, err
	}
	if viewID != "" {
		current, err := projectPanoramaView(ctx, tx, actor, before)
		if err != nil {
			return PanoramaView{}, err
		}
		if current.UnavailableSources != 0 && !input.RemoveUnavailableSources {
			return PanoramaView{}, conflict("panorama_view_sources_unavailable", "部分来源配置不可访问，请确认移除后再保存")
		}
	}
	if input.DefaultOperations == nil && before.DefaultOperations != nil {
		operations, err := normalizePanoramaOperations(*before.DefaultOperations)
		if err != nil {
			return PanoramaView{}, err
		}
		input.DefaultOperations = &operations
	}
	if input.DefaultOperations != nil && !input.DefaultOperations.active() {
		input.DefaultOperations = nil
	}
	if defaults := input.WorkloadTimelineDefaults; defaults != nil && workloadDefaultsAvailable {
		workloadDefaultsAvailable = validatePanoramaWorkloadTimelineNodeFilterSources(defaults.NodeFilters, input.Sources)
		if workloadDefaultsAvailable {
			projects := make([]string, 0, len(input.Sources))
			for _, source := range input.Sources {
				projects = append(projects, source.ProjectID)
			}
			workloadDefaultsAvailable, err = panoramaWorkloadTimelineDefaultsAvailable(ctx, tx, actor, input.SpaceID, projects, *defaults)
			if err != nil {
				return PanoramaView{}, err
			}
		}
		if workloadDefaultsSpecified && !workloadDefaultsAvailable {
			return PanoramaView{}, invalidPanoramaWorkloadTimelineDefaults()
		}
	}
	input.RemoveUnavailableSources = false
	view := PanoramaView{PanoramaViewInput: input, ID: viewID, CanEdit: true, CanDelete: before.CanDelete,
		CanManageAccess: before.CanManageAccess, AccessMode: before.AccessMode, columnKinds: kinds,
		WorkloadNavigationPublished: before.WorkloadNavigationPublished && input.WorkloadTimelineDefaults != nil}
	if view.DefaultOperations != nil {
		sources, err := loadPanoramaQuerySources(ctx, tx, actor, view, false)
		if err != nil {
			return PanoramaView{}, err
		}
		if !validPanoramaDefaultOperations(*view.DefaultOperations, panoramaOperationKinds(view, sources)) {
			return PanoramaView{}, invalid("invalid_panorama_view_defaults", "默认筛选、排序或分组须使用当前可用的聚合列和匹配的比较值")
		}
	}
	data, err := panoramaViewSettings(input, kinds, view.WorkloadNavigationPublished)
	if err != nil {
		return PanoramaView{}, err
	}
	eventType := "space.panorama_view_created"
	if viewID == "" {
		view.ID, view.Revision = uuid.NewString(), 1
		view.CanDelete = true
		if view.Visibility == "shared" {
			view.AccessMode, view.CanManageAccess = access.Mode, true
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO panorama_views (tenant_id, space_id, id, created_by_member_id, visibility, revision, settings, access_mode)
			VALUES ($1, $2, $3, $4, $5, $6, $7, $8)`, actor.TenantID, view.SpaceID, view.ID, actor.MemberID, view.Visibility, view.Revision, string(data), access.Mode)
		if err == nil {
			err = replacePanoramaViewGrants(ctx, tx, actor.TenantID, view, ViewAccessSettings{}, access)
		}
		if err == nil {
			_, err = insertPanoramaViewRecords(ctx, tx, actor.TenantID, view.ID, seed)
		}
	} else {
		previousInput, err := normalizePanoramaView(before.PanoramaViewInput)
		if err != nil {
			return PanoramaView{}, err
		}
		previous, err := panoramaViewSettings(previousInput, before.columnKinds, before.WorkloadNavigationPublished)
		if err != nil {
			return PanoramaView{}, err
		}
		if bytes.Equal(previous, data) {
			return projectPanoramaWorkloadTimelineDefaults(before, input.WorkloadTimelineDefaults, workloadDefaultsAvailable), tx.Commit()
		}
		eventType = "space.panorama_view_updated"
		view.Revision++
		_, err = tx.ExecContext(ctx, `UPDATE panorama_views SET revision = $3, settings = $4 WHERE tenant_id = $1 AND id = $2`,
			actor.TenantID, view.ID, view.Revision, string(data))
		if err == nil && view.Scope == viewScopeFixed {
			err = prunePanoramaViewRecords(ctx, tx, actor.TenantID, before, view.Sources)
		}
		if err != nil {
			return PanoramaView{}, err
		}
	}
	if err != nil {
		return PanoramaView{}, err
	}
	if viewID == "" || before.Name != view.Name {
		if err := writeCatalogSearchTitle(ctx, tx, actor.TenantID, "", "view", view.ID, view.Name); err != nil {
			return PanoramaView{}, err
		}
	}
	if err := appendPanoramaViewEvent(ctx, tx, actor, view, eventType); err != nil {
		return PanoramaView{}, err
	}
	return projectPanoramaWorkloadTimelineDefaults(view, input.WorkloadTimelineDefaults, workloadDefaultsAvailable), tx.Commit()
}

func (s *Store) DeletePanoramaView(ctx context.Context, actor Principal, viewID string, revision int64) error {
	if !configIdentifier.MatchString(viewID) || revision < 1 {
		return invalid("invalid_panorama_view_revision", "请选择有效的全景视图和当前修订号")
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
		return err
	}
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return err
	}
	if !view.CanDelete {
		return &Error{Code: "space_admin_required", Message: "需要空间管理员权限", Status: 403}
	}
	command := view.PanoramaViewInput
	command.Revision = revision
	if err := panoramaViewSpaceWriteAccess(ctx, tx, actor, command, true); err != nil {
		return err
	}
	view, err = panoramaViewForUpdate(ctx, tx, actor, viewID, command)
	if err != nil {
		return err
	}
	err = tx.QueryRowContext(ctx, `UPDATE panorama_views SET deleted_at=clock_timestamp(),deleted_by_member_id=$5,revision=revision+1
		WHERE (tenant_id,space_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NULL RETURNING revision`,
		actor.TenantID, view.SpaceID, view.ID, view.Revision, actor.MemberID).Scan(&view.Revision)
	if errors.Is(err, sql.ErrNoRows) {
		return stalePanoramaViewRevision()
	}
	if err != nil {
		return err
	}
	if err := writeCatalogSearchTitle(ctx, tx, actor.TenantID, "", "view", view.ID, ""); err != nil {
		return err
	}
	if err := appendPanoramaViewEvent(ctx, tx, actor, view, "space.panorama_view_deleted"); err != nil {
		return err
	}
	return tx.Commit()
}

func lockPanoramaTenant(ctx context.Context, tx *sql.Tx, actor Principal) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	return lockTenantDirectory(ctx, tx, actor.TenantID, false)
}

func panoramaViewSpaceWriteAccess(ctx context.Context, tx *sql.Tx, actor Principal, input PanoramaViewInput, lock bool) error {
	if input.Visibility == "shared" {
		_, err := requireSpaceAdmin(ctx, tx, actor, input.SpaceID, lock)
		return err
	}
	_, err := spaceAccess(ctx, tx, actor, input.SpaceID, lock)
	return err
}

func panoramaViewForUpdate(ctx context.Context, tx *sql.Tx, actor Principal, viewID string, input PanoramaViewInput) (PanoramaView, error) {
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaView{}, err
	}
	if !view.CanEdit {
		return PanoramaView{}, panoramaViewEditForbidden()
	}
	if input.SpaceID != view.SpaceID || input.Visibility != view.Visibility {
		return PanoramaView{}, invalid("invalid_panorama_view_scope", "视图所属空间和共享范围在创建后固定")
	}
	if view.Revision != input.Revision {
		return PanoramaView{}, stalePanoramaViewRevision()
	}
	return view, nil
}

func panoramaViewSettings(input PanoramaViewInput, kinds map[string]string, workloadNavigationPublished bool) ([]byte, error) {
	input.Revision, input.RemoveUnavailableSources = 0, false
	input.Access, input.Records = nil, nil
	data, err := json.Marshal(panoramaViewSettingsData{
		PanoramaViewInput: input, ColumnKinds: kinds, WorkloadNavigationPublished: workloadNavigationPublished,
	})
	if err != nil {
		return nil, err
	}
	if len(data) > maxProjectDefinitionBytes {
		return nil, invalid("panorama_view_limit", "全景视图配置最多 1 MiB")
	}
	return data, nil
}

func appendPanoramaViewEvent(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView, eventType string) error {
	if view.Visibility != "shared" {
		return nil
	}
	resource := eventResource{Type: "panorama_view", ID: view.ID, Revision: view.Revision}
	data := map[string]any{"viewId": view.ID, "revision": view.Revision}
	return appendSpaceEvent(ctx, tx, actor, view.SpaceID, eventType, resource, time.Now().UTC(), data, data)
}
