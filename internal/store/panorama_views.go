package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"

	"ones.local/backend/internal/viewskit"
)

type (
	PanoramaViewSource        = viewskit.PanoramaViewSource
	PanoramaViewColumnMapping = viewskit.PanoramaViewColumnMapping
	PanoramaViewColumn        = viewskit.PanoramaViewColumn
	PanoramaViewInput         = viewskit.PanoramaViewInput
	PanoramaView              = viewskit.PanoramaView
)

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
	if err := row.Scan(&view.ID, &spaceID, &visibility, &view.RowRevision, &view.ActiveGeneration, &settings, &view.AccessMode,
		&view.CanEdit, &view.CanDelete, &view.CanManageAccess, &view.MemberGrantDirect); err != nil {
		return PanoramaView{}, err
	}
	var stored panoramaViewSettingsData
	if err := json.Unmarshal(settings, &stored); err != nil {
		return PanoramaView{}, err
	}
	view.PanoramaViewInput, view.ColumnKinds = stored.PanoramaViewInput, stored.ColumnKinds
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
			visible.MembershipFingerprint, visible.VisibleMembershipCount, err = panoramaVisibleMembershipFingerprint(ctx, tx, sources)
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
