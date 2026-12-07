package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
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
	DefaultOperations        *PanoramaViewOperations           `json:"defaultOperations,omitempty"`
	WorkloadTimelineDefaults *PanoramaWorkloadTimelineDefaults `json:"workloadTimelineDefaults,omitempty"`
	Access                   *ViewAccessSettings               `json:"access,omitempty"`
	Records                  *[]PanoramaViewRecordRef          `json:"records,omitempty"`
}

type PanoramaView struct {
	PanoramaViewInput
	Revision                    PanoramaSettingsRevision `json:"revision"`
	ID                          string                   `json:"id"`
	AccessMode                  string                   `json:"accessMode,omitempty"`
	CanEdit                     bool                     `json:"canEdit"`
	CanDelete                   bool                     `json:"canDelete"`
	CanManageAccess             bool                     `json:"canManageAccess"`
	HasWorkloadTimelineDefaults bool                     `json:"hasWorkloadTimelineDefaults,omitempty"`
	WorkloadNavigationPublished bool                     `json:"workloadNavigationPublished,omitempty"`
	columnKinds                 map[string]string
	memberGrantDirect           bool
	rowRevision                 int64
	activeGeneration            int64
	membershipFingerprint       string
	visibleMembershipCount      int
}

type panoramaViewSettingsData struct {
	PanoramaViewInput
	ColumnKinds                 map[string]string `json:"columnKinds,omitempty"`
	WorkloadNavigationPublished bool              `json:"workloadNavigationPublished,omitempty"`
}

const panoramaViewRowColumns = `v.id, v.space_id, v.visibility, v.revision, v.active_generation, v.settings`

var panoramaViewSelect = `SELECT ` + panoramaViewRowColumns + `,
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
	var settings []byte
	if err := row.Scan(&view.ID, &spaceID, &visibility, &view.rowRevision, &view.activeGeneration, &settings, &view.AccessMode,
		&view.CanEdit, &view.CanDelete, &view.CanManageAccess, &view.memberGrantDirect); err != nil {
		return PanoramaView{}, err
	}
	var stored panoramaViewSettingsData
	if err := json.Unmarshal(settings, &stored); err != nil {
		return PanoramaView{}, err
	}
	view.PanoramaViewInput, view.columnKinds = stored.PanoramaViewInput, stored.ColumnKinds
	view.SpaceID, view.Visibility = spaceID, visibility
	view.Access, view.Records = nil, nil
	view.HasWorkloadTimelineDefaults = view.WorkloadTimelineDefaults != nil
	view.WorkloadNavigationPublished = stored.WorkloadNavigationPublished
	return view, nil
}

// Query callers receive the authorized raw definition inside their own read snapshot.
func findPanoramaView(ctx context.Context, tx *sql.Tx, actor Principal, viewID string) (PanoramaView, error) {
	authorization, err := panoramaMemberReadScope(tx, actor)
	if err != nil {
		return PanoramaView{}, err
	}
	view, err := scanPanoramaView(authorization.Transaction().QueryRowContext(ctx, panoramaViewSelect+" AND v.id = $3",
		authorization.TenantID(), authorization.Subject().MemberID(), viewID))
	if errors.Is(err, sql.ErrNoRows) {
		err = panoramaViewMissing()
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
	authorization, err := panoramaMemberReadScope(tx, actor)
	if err != nil {
		return nil, err
	}
	views, err := queryRows(ctx, authorization.Transaction(), scanPanoramaView, panoramaViewSelect+" ORDER BY v.settings->>'name', v.id",
		authorization.TenantID(), authorization.Subject().MemberID())
	if err != nil {
		return nil, err
	}
	for i := range views {
		visible, err := projectPanoramaViewDetail(ctx, tx, actor, views[i])
		if err != nil {
			return nil, err
		}
		views[i] = summarizePanoramaView(visible)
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
	var operationKinds map[string]string
	visible.DefaultOperations = nil
	visible.WorkloadTimelineDefaults = nil
	visible.HasWorkloadTimelineDefaults, visible.WorkloadNavigationPublished = false, false
	if len(visible.Columns) > 0 || checkingWorkloadSources || visible.Scope == viewScopeFixed {
		// Readable pins may belong to a type the caller cannot configure.
		sources, err := loadPanoramaQuerySources(ctx, tx, actor, view, false)
		if err != nil {
			return PanoramaView{}, err
		}
		operationKinds = panoramaOperationKinds(visible, sources)
		if checkingWorkloadSources {
			for _, source := range sources {
				projectIDs = append(projectIDs, source.access.projectID)
				readable = append(readable, source.source)
			}
		}
		if view.DefaultOperations != nil && validPanoramaDefaultOperations(*view.DefaultOperations, operationKinds) {
			visible.DefaultOperations = view.DefaultOperations
		}
		if visible.Scope == viewScopeFixed {
			visible.membershipFingerprint, visible.visibleMembershipCount, err = panoramaVisibleMembershipFingerprint(ctx, tx, sources)
			if err != nil {
				return PanoramaView{}, err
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
		if available {
			visible.WorkloadTimelineDefaults = defaults
			visible.HasWorkloadTimelineDefaults = true
			visible.WorkloadNavigationPublished = view.WorkloadNavigationPublished
		}
	}
	if !visible.CanEdit {
		visible = summarizePanoramaView(visible)
	}
	for i := range visible.Columns {
		visible.Columns[i].OperationsKind = operationKinds[visible.Columns[i].ID]
	}
	visible.Revision, err = panoramaSettingsRevisionFor(actor, visible)
	return visible, err
}

func (s *Store) CreatePanoramaView(ctx context.Context, actor Principal, input PanoramaViewInput) (PanoramaView, error) {
	ctx = s.withSearchWriter(ctx)
	if err := normalizePanoramaViewScope(&input); err != nil {
		return PanoramaView{}, err
	}
	input, err := normalizePanoramaView(input)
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
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PanoramaView{}, err
	}
	defer tx.Rollback()
	if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
		return PanoramaView{}, err
	}
	if err := panoramaViewSpaceWriteAccess(ctx, tx, actor, input, false); err != nil {
		return PanoramaView{}, err
	}
	workloadTeams, err := lockPanoramaWorkloadDefaultTeams(ctx, tx, actor, input.SpaceID, input.WorkloadTimelineDefaults)
	if err != nil {
		return PanoramaView{}, err
	}
	if !workloadTeams {
		return PanoramaView{}, invalidPanoramaWorkloadTimelineDefaults()
	}
	if err := lockPanoramaProjectsForWrite(ctx, tx, actor, nil, input.Sources); err != nil {
		return PanoramaView{}, err
	}
	if err := panoramaViewSpaceWriteAccess(ctx, tx, actor, input, true); err != nil {
		return PanoramaView{}, err
	}
	if err := lockPanoramaSourceGroupsForWrite(ctx, tx, actor, nil, input.Sources); err != nil {
		return PanoramaView{}, err
	}
	kinds, err := validatePanoramaSourcesForWrite(ctx, tx, actor, input)
	if err != nil {
		return PanoramaView{}, err
	}
	if err := checkPanoramaViewRecords(ctx, tx, actor, input.Sources, nil, seed, true); err != nil {
		return PanoramaView{}, err
	}
	id, err := newSystemID()
	if err != nil {
		return PanoramaView{}, err
	}
	view := PanoramaView{PanoramaViewInput: input, ID: id, rowRevision: 1, activeGeneration: 1,
		CanEdit: true, CanDelete: true, columnKinds: kinds}
	if view.Visibility == "shared" {
		view.AccessMode, view.CanManageAccess = access.Mode, true
	}
	if view.DefaultOperations != nil && !view.DefaultOperations.active() {
		view.DefaultOperations = nil
	}
	checked, err := projectPanoramaViewDetail(ctx, tx, actor, view)
	if err != nil {
		return PanoramaView{}, err
	}
	if view.DefaultOperations != nil && checked.DefaultOperations == nil {
		return PanoramaView{}, invalid("invalid_panorama_view_defaults", "默认筛选、排序或分组须使用当前可用的聚合列和匹配的比较值")
	}
	if view.WorkloadTimelineDefaults != nil && checked.WorkloadTimelineDefaults == nil {
		return PanoramaView{}, invalidPanoramaWorkloadTimelineDefaults()
	}
	data, err := marshalPanoramaViewSettings(view.PanoramaViewInput, kinds, false)
	if err != nil {
		return PanoramaView{}, err
	}
	if len(data) > maxProjectDefinitionBytes {
		return PanoramaView{}, invalid("panorama_view_limit", "全景视图配置最多 1 MiB")
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO panorama_views (tenant_id, space_id, id, created_by_member_id, visibility, revision, settings, access_mode)
		VALUES ($1,$2,$3,$4,$5,1,$6,$7)`, actor.TenantID, view.SpaceID, view.ID, actor.MemberID, view.Visibility, string(data), access.Mode)
	if err != nil {
		return PanoramaView{}, err
	}
	if err := replacePanoramaViewGrants(ctx, tx, actor.TenantID, view, ViewAccessSettings{}, access); err != nil {
		return PanoramaView{}, err
	}
	if _, err := insertPanoramaViewRecords(ctx, tx, actor.TenantID, view.ID, seed); err != nil {
		return PanoramaView{}, err
	}
	if err := writeCatalogSearchTitle(ctx, tx, actor.TenantID, "", "view", view.ID, view.Name); err != nil {
		return PanoramaView{}, err
	}
	if err := s.appendPanoramaViewEvent(ctx, tx, actor, view, "space.panorama_view_created"); err != nil {
		return PanoramaView{}, err
	}
	visible, err := projectPanoramaViewDetail(ctx, tx, actor, view)
	if err != nil {
		return PanoramaView{}, err
	}
	return visible, tx.Commit()
}

func (s *Store) DeletePanoramaView(ctx context.Context, actor Principal, viewID string, revision PanoramaSettingsRevision) error {
	ctx = s.withSearchWriter(ctx)
	if !configIdentifier.MatchString(viewID) || !ValidPanoramaSettingsRevision(revision) {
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
	if err := panoramaViewSpaceWriteAccess(ctx, tx, actor, command, true); err != nil {
		return err
	}
	view, err = findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return err
	}
	if !view.CanDelete {
		return &Error{Code: "space_admin_required", Message: "需要空间管理员权限", Status: 403}
	}
	visible, err := projectPanoramaViewDetail(ctx, tx, actor, view)
	if err != nil {
		return err
	}
	if visible.Revision != revision {
		return stalePanoramaViewRevision()
	}
	err = tx.QueryRowContext(ctx, `UPDATE panorama_views SET deleted_at=clock_timestamp(),deleted_by_member_id=$5,revision=revision+1
		WHERE (tenant_id,space_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NULL RETURNING revision`,
		actor.TenantID, view.SpaceID, view.ID, view.rowRevision, actor.MemberID).Scan(&view.rowRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return stalePanoramaViewRevision()
	}
	if err != nil {
		return err
	}
	if err := writeCatalogSearchTitle(ctx, tx, actor.TenantID, "", "view", view.ID, ""); err != nil {
		return err
	}
	if err := s.appendPanoramaViewEvent(ctx, tx, actor, view, "space.panorama_view_deleted"); err != nil {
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

func marshalPanoramaViewSettings(input PanoramaViewInput, kinds map[string]string, workloadNavigationPublished bool) ([]byte, error) {
	input.Access, input.Records = nil, nil
	return json.Marshal(panoramaViewSettingsData{
		PanoramaViewInput: input, ColumnKinds: kinds, WorkloadNavigationPublished: workloadNavigationPublished,
	})
}

func (s *Store) appendPanoramaViewEvent(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView, eventType string) error {
	if view.Visibility != "shared" {
		return nil
	}
	resource := eventResource{Type: "panorama_view", ID: view.ID}
	data := map[string]any{"viewId": view.ID}
	return s.appendSpaceEvent(ctx, tx, actor, view.SpaceID, eventType, resource, time.Now().UTC(), data, data)
}
