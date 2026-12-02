package store

import (
	"context"
	"database/sql"
	"slices"
)

type PanoramaWorkloadNavigationView struct {
	ViewID  string `json:"viewId"`
	SpaceID string `json:"spaceId"`
	Name    string `json:"name"`
}

type PanoramaWorkloadNavigation struct {
	System   []PanoramaWorkloadNavigationView `json:"system"`
	Personal []PanoramaWorkloadViewPin        `json:"personal"`
}

func (s *Store) PanoramaWorkloadNavigation(ctx context.Context, actor Principal, spaceID string) (PanoramaWorkloadNavigation, error) {
	if actor.IsApplication() {
		return PanoramaWorkloadNavigation{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(spaceID) {
		return PanoramaWorkloadNavigation{}, invalid("invalid_panorama_workload_navigation", "请选择有效的空间")
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PanoramaWorkloadNavigation{}, err
	}
	defer tx.Rollback()
	if _, err := spaceAccess(ctx, tx, actor, spaceID, false); err != nil {
		return PanoramaWorkloadNavigation{}, err
	}
	candidates, err := queryRows(ctx, tx, scanPanoramaView, panoramaViewSelect+`
		AND v.space_id=$3 AND v.visibility='shared' AND v.access_mode='space'
		AND v.settings->'workloadNavigationPublished'='true'::jsonb
		AND jsonb_typeof(v.settings->'workloadTimelineDefaults')='object'
		AND NOT EXISTS (SELECT 1 FROM panorama_view_member_grants grant_row
			WHERE (grant_row.tenant_id,grant_row.view_id,grant_row.role)=(v.tenant_id,v.id,'collaborator'))
		AND NOT EXISTS (SELECT 1 FROM panorama_view_group_grants grant_row
			WHERE (grant_row.tenant_id,grant_row.view_id,grant_row.role)=(v.tenant_id,v.id,'collaborator'))
		ORDER BY (v.settings->>'name') COLLATE "C",v.id COLLATE "C"`, actor.TenantID, actor.MemberID, spaceID)
	if err != nil {
		return PanoramaWorkloadNavigation{}, err
	}
	system := make([]PanoramaWorkloadNavigationView, 0, len(candidates))
	for _, view := range candidates {
		available, err := panoramaReadableWorkloadDefaults(ctx, tx, actor, view)
		if err != nil {
			return PanoramaWorkloadNavigation{}, err
		}
		if available {
			system = append(system, PanoramaWorkloadNavigationView{ViewID: view.ID, SpaceID: view.SpaceID, Name: view.Name})
		}
	}
	personal, err := loadPanoramaWorkloadViewPins(ctx, tx, actor, spaceID)
	if err != nil {
		return PanoramaWorkloadNavigation{}, err
	}
	published := indexBy(system, func(entry PanoramaWorkloadNavigationView) string { return entry.ViewID })
	personal = slices.DeleteFunc(personal, func(pin PanoramaWorkloadViewPin) bool {
		_, duplicate := published[pin.ViewID]
		return duplicate
	})
	return PanoramaWorkloadNavigation{System: system, Personal: personal}, tx.Commit()
}
