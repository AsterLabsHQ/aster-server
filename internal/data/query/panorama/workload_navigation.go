package panorama

import (
	"context"
	"database/sql"
	"encoding/json"
	"slices"

	"github.com/AsterLabsHQ/aster-server/internal/biz/authz"
	"github.com/AsterLabsHQ/aster-server/internal/biz/errs"
	panoramaquery "github.com/AsterLabsHQ/aster-server/internal/biz/query/panorama"
	platformdb "github.com/AsterLabsHQ/aster-server/internal/data/db"
)

// PanoramaWorkloadNavigation lists the space's system-published and personally pinned workload views.
func (s *Service) PanoramaWorkloadNavigation(ctx context.Context, subject authz.Subject, spaceID string) (panoramaquery.WorkloadNavigation, error) {
	if err := requireMemberSubject(subject, errs.Concealed("space_not_found", "空间不存在或无法访问")); err != nil {
		return panoramaquery.WorkloadNavigation{}, err
	}
	if !configIdentifier.MatchString(spaceID) {
		return panoramaquery.WorkloadNavigation{}, errs.Invalid("invalid_panorama_workload_navigation", "请选择有效的空间")
	}
	var navigation panoramaquery.WorkloadNavigation
	err := s.tx.ReadOnly(ctx, func(tx *sql.Tx) error {
		if err := requireSpaceAccess(ctx, tx, subject, spaceID); err != nil {
			return err
		}
		query := panoramaViewSelectSQL + `
			AND v.space_id=$3 AND v.visibility='shared' AND v.access_mode='space'
			AND v.settings->'workloadNavigationPublished'='true'::jsonb
			AND jsonb_typeof(v.settings->'workloadTimelineDefaults')='object'
			AND NOT EXISTS (SELECT 1 FROM panorama_view_member_grants grant_row
				WHERE (grant_row.tenant_id,grant_row.view_id,grant_row.role)=(v.tenant_id,v.id,'collaborator'))
			AND NOT EXISTS (SELECT 1 FROM panorama_view_group_grants grant_row
				WHERE (grant_row.tenant_id,grant_row.view_id,grant_row.role)=(v.tenant_id,v.id,'collaborator'))
			ORDER BY (v.settings->>'name') COLLATE "C",v.id COLLATE "C"`
		rows, err := tx.QueryContext(ctx, query, subject.TenantID(), subject.MemberID(), spaceID)
		if err != nil {
			return err
		}
		candidates, err := platformdb.ScanRows(rows, scanPanoramaView)
		if err != nil {
			return err
		}
		system := make([]panoramaquery.WorkloadNavigationView, 0, len(candidates))
		for _, view := range candidates {
			available, err := panoramaReadableWorkloadDefaults(ctx, tx, subject, view)
			if err != nil {
				return err
			}
			if available {
				system = append(system, panoramaquery.WorkloadNavigationView{ViewID: view.ID, SpaceID: view.SpaceID, Name: view.Name})
			}
		}
		personal, err := loadPanoramaWorkloadViewPins(ctx, tx, subject, spaceID)
		if err != nil {
			return err
		}
		published := indexBy(system, func(entry panoramaquery.WorkloadNavigationView) string { return entry.ViewID })
		personal = slices.DeleteFunc(personal, func(pin panoramaquery.WorkloadViewPin) bool {
			_, duplicate := published[pin.ViewID]
			return duplicate
		})
		navigation = panoramaquery.WorkloadNavigation{System: system, Personal: personal}
		return nil
	})
	return navigation, err
}

func loadPanoramaWorkloadViewPins(ctx context.Context, tx *sql.Tx, subject authz.Subject, spaceID string) ([]panoramaquery.WorkloadViewPin, error) {
	type candidate struct {
		pin      panoramaquery.WorkloadViewPin
		settings storedPanoramaViewSettings
	}
	query := `WITH visible AS (` + panoramaViewSelectSQL + `
		AND v.space_id=$3 AND jsonb_typeof(v.settings->'workloadTimelineDefaults')='object'
	) SELECT visible.id,visible.space_id,visible.settings->>'name',pin.pinned_at,visible.settings
	FROM panorama_workload_view_pins pin JOIN visible ON visible.id=pin.view_id
	WHERE (pin.tenant_id,pin.member_id)=($1,$2)
	ORDER BY pin.pinned_at DESC,pin.view_id COLLATE "C"`
	rows, err := tx.QueryContext(ctx, query, subject.TenantID(), subject.MemberID(), spaceID)
	if err != nil {
		return nil, err
	}
	candidates, err := platformdb.ScanRows(rows, func(row platformdb.RowScanner) (candidate, error) {
		var entry candidate
		var settings []byte
		if err := row.Scan(&entry.pin.ViewID, &entry.pin.SpaceID, &entry.pin.Name, &entry.pin.PinnedAt, &settings); err != nil {
			return candidate{}, err
		}
		entry.pin.PinnedAt = entry.pin.PinnedAt.UTC()
		if err := json.Unmarshal(settings, &entry.settings); err != nil {
			return candidate{}, err
		}
		return entry, nil
	})
	if err != nil {
		return nil, err
	}
	pins := make([]panoramaquery.WorkloadViewPin, 0, len(candidates))
	for _, entry := range candidates {
		view := storedPanoramaView{
			ID:                       entry.pin.ViewID,
			SpaceID:                  entry.pin.SpaceID,
			Name:                     entry.settings.Name,
			Sources:                  entry.settings.Sources,
			Columns:                  entry.settings.Columns,
			WorkloadTimelineDefaults: entry.settings.WorkloadTimelineDefaults,
			ColumnKinds:              entry.settings.ColumnKinds,
		}
		available, err := panoramaReadableWorkloadDefaults(ctx, tx, subject, view)
		if err != nil {
			return nil, err
		}
		if available {
			pins = append(pins, entry.pin)
		}
	}
	return pins, nil
}
