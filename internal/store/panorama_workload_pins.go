package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"time"
)

type PanoramaWorkloadViewPin struct {
	ViewID   string    `json:"viewId"`
	SpaceID  string    `json:"spaceId"`
	Name     string    `json:"name"`
	PinnedAt time.Time `json:"pinnedAt"`
}

func authorizePanoramaWorkloadPinScope(actor Principal, id string) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(id) {
		return invalid("invalid_panorama_workload_pin", "请选择有效的空间或人员排期视图")
	}
	return nil
}

func (s *Store) PanoramaWorkloadViewPins(ctx context.Context, actor Principal, spaceID string) ([]PanoramaWorkloadViewPin, error) {
	if err := authorizePanoramaWorkloadPinScope(actor, spaceID); err != nil {
		return nil, err
	}
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := spaceAccess(ctx, tx, actor, spaceID, false); err != nil {
		return nil, err
	}
	pins, err := loadPanoramaWorkloadViewPins(ctx, tx, actor, spaceID)
	if err != nil {
		return nil, err
	}
	return pins, tx.Commit()
}

func loadPanoramaWorkloadViewPins(ctx context.Context, tx *sql.Tx, actor Principal, spaceID string) ([]PanoramaWorkloadViewPin, error) {
	type candidate struct {
		pin      PanoramaWorkloadViewPin
		settings panoramaViewSettingsData
	}
	candidates, err := queryRows(ctx, tx, func(row scanner) (candidate, error) {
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
	}, `WITH visible AS (`+panoramaViewSelect+`
		AND v.space_id=$3 AND jsonb_typeof(v.settings->'workloadTimelineDefaults')='object'
	) SELECT visible.id,visible.space_id,visible.settings->>'name',pin.pinned_at,visible.settings
	FROM panorama_workload_view_pins pin JOIN visible ON visible.id=pin.view_id
	WHERE (pin.tenant_id,pin.member_id)=($1,$2)
	ORDER BY pin.pinned_at DESC,pin.view_id COLLATE "C"`, actor.TenantID, actor.MemberID, spaceID)
	if err != nil {
		return nil, err
	}
	pins := make([]PanoramaWorkloadViewPin, 0, len(candidates))
	for _, entry := range candidates {
		view := PanoramaView{PanoramaViewInput: entry.settings.PanoramaViewInput, ID: entry.pin.ViewID}
		view.SpaceID = entry.pin.SpaceID
		available, err := panoramaReadableWorkloadDefaults(ctx, tx, actor, view)
		if err != nil {
			return nil, err
		}
		if available {
			pins = append(pins, entry.pin)
		}
	}
	return pins, nil
}

func (s *Store) PinPanoramaWorkloadView(ctx context.Context, actor Principal, viewID string) (PanoramaWorkloadViewPin, error) {
	if err := authorizePanoramaWorkloadPinScope(actor, viewID); err != nil {
		return PanoramaWorkloadViewPin{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PanoramaWorkloadViewPin{}, err
	}
	defer tx.Rollback()
	if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
		return PanoramaWorkloadViewPin{}, err
	}
	// Lock a visible view before inserting the reference so deletion and saved
	// settings changes serialize with the pin without locking the whole space.
	_, err = scanPanoramaView(tx.QueryRowContext(ctx, panoramaViewSelect+" AND v.id=$3 FOR SHARE OF v", actor.TenantID, actor.MemberID, viewID))
	if errors.Is(err, sql.ErrNoRows) {
		return PanoramaWorkloadViewPin{}, missing("panorama_view_not_found", "全景视图不存在或无法访问")
	}
	if err != nil {
		return PanoramaWorkloadViewPin{}, err
	}
	// The view lock may have waited behind an access change. Recheck in a
	// fresh snapshot before returning view metadata or writing the pin.
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaWorkloadViewPin{}, err
	}
	available, err := panoramaReadableWorkloadDefaults(ctx, tx, actor, view)
	if err != nil {
		return PanoramaWorkloadViewPin{}, err
	}
	if !available {
		return PanoramaWorkloadViewPin{}, panoramaWorkloadDefaultsUnavailable()
	}
	pin := PanoramaWorkloadViewPin{ViewID: view.ID, SpaceID: view.SpaceID, Name: view.Name}
	err = tx.QueryRowContext(ctx, `INSERT INTO panorama_workload_view_pins AS pin (tenant_id,member_id,view_id) VALUES ($1,$2,$3)
		ON CONFLICT (tenant_id,member_id,view_id) DO UPDATE SET pinned_at=pin.pinned_at
		RETURNING pinned_at`, actor.TenantID, actor.MemberID, view.ID).Scan(&pin.PinnedAt)
	if err != nil {
		return PanoramaWorkloadViewPin{}, err
	}
	pin.PinnedAt = pin.PinnedAt.UTC()
	return pin, tx.Commit()
}

func (s *Store) UnpinPanoramaWorkloadView(ctx context.Context, actor Principal, viewID string) error {
	if err := authorizePanoramaWorkloadPinScope(actor, viewID); err != nil {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
		return err
	}
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM panorama_workload_view_pins WHERE (tenant_id,member_id,view_id)=($1,$2,$3)`,
		actor.TenantID, actor.MemberID, viewID); err != nil {
		return err
	}
	return tx.Commit()
}
