package store

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
)

type PanoramaViewRecordRef struct {
	ProjectID string `json:"projectId"`
	RecordID  string `json:"recordId"`
}

type PanoramaViewMembershipInput struct {
	Revision      PanoramaSettingsRevision `json:"revision"`
	AddRecords    []PanoramaViewRecordRef  `json:"addRecords,omitempty"`
	RemoveRecords []PanoramaViewRecordRef  `json:"removeRecords,omitempty"`
}

func normalizePanoramaViewScope(input *PanoramaViewInput) error {
	switch input.Scope {
	case "", viewScopeCondition:
		input.Scope = ""
	case viewScopeFixed:
	default:
		return invalid("invalid_panorama_view_scope", "请选择条件范围或固定范围全景视图")
	}
	return nil
}

func normalizePanoramaViewRefs(refs []PanoramaViewRecordRef, seen map[PanoramaViewRecordRef]bool) ([]PanoramaViewRecordRef, error) {
	for _, ref := range refs {
		if !configIdentifier.MatchString(ref.ProjectID) || !ValidWorkItemID(ref.RecordID) || seen[ref] {
			return nil, invalidPanoramaViewMembership()
		}
		seen[ref] = true
	}
	refs = slices.Clone(refs)
	slices.SortFunc(refs, func(a, b PanoramaViewRecordRef) int {
		if comparison := cmp.Compare(a.ProjectID, b.ProjectID); comparison != 0 {
			return comparison
		}
		return cmp.Compare(a.RecordID, b.RecordID)
	})
	return refs, nil
}

func panoramaViewMembershipSeed(input PanoramaViewInput) ([]PanoramaViewRecordRef, error) {
	if input.Records == nil {
		return nil, nil
	}
	if input.Scope != viewScopeFixed || len(*input.Records) > maxFixedViewMembershipEdit {
		return nil, invalidPanoramaViewMembership()
	}
	return normalizePanoramaViewRefs(*input.Records, make(map[PanoramaViewRecordRef]bool, len(*input.Records)))
}

func normalizePanoramaViewMembership(input PanoramaViewMembershipInput) (PanoramaViewMembershipInput, error) {
	total := len(input.AddRecords) + len(input.RemoveRecords)
	if total == 0 || total > maxFixedViewMembershipEdit {
		return PanoramaViewMembershipInput{}, invalidPanoramaViewMembership()
	}
	seen := make(map[PanoramaViewRecordRef]bool, total)
	var err error
	input.AddRecords, err = normalizePanoramaViewRefs(input.AddRecords, seen)
	if err != nil {
		return PanoramaViewMembershipInput{}, err
	}
	input.RemoveRecords, err = normalizePanoramaViewRefs(input.RemoveRecords, seen)
	return input, err
}

func invalidPanoramaViewMembership() error {
	return invalid("invalid_panorama_view_membership", "请选择可访问且属于视图来源的工作项，单次最多 500 项且增删不能重复")
}

func (s *Store) UpdatePanoramaViewMembership(ctx context.Context, actor Principal, viewID string,
	input PanoramaViewMembershipInput,
) (PanoramaView, error) {
	if actor.IsApplication() {
		return PanoramaView{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(viewID) || !ValidPanoramaSettingsRevision(input.Revision) {
		return PanoramaView{}, invalid("invalid_panorama_view_revision", "请选择有效的全景视图和当前修订号")
	}
	input, err := normalizePanoramaViewMembership(input)
	if err != nil {
		return PanoramaView{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return PanoramaView{}, err
	}
	defer tx.Rollback()
	if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
		return PanoramaView{}, err
	}
	view, err := panoramaViewForMembership(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaView{}, err
	}
	// The touched source projects must precede the home space in the lock order.
	// Re-read the view under its home lock before relying on its source set.
	roles, err := lockPanoramaMembershipProjects(ctx, tx, actor, view.Sources, input)
	if err != nil {
		return PanoramaView{}, err
	}
	if _, err := panoramaSpaceAccess(ctx, tx, actor, view.SpaceID, "panorama_view.edit", true); err != nil {
		return PanoramaView{}, err
	}
	view, err = panoramaViewForMembership(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaView{}, err
	}
	if err := lockPanoramaGroupCollaborator(ctx, tx, actor, view); err != nil {
		return PanoramaView{}, err
	}
	if err := checkPanoramaViewRecords(ctx, tx, actor, view.Sources, roles, input.AddRecords, true); err != nil {
		return PanoramaView{}, err
	}
	if err := checkPanoramaViewRecords(ctx, tx, actor, view.Sources, roles, input.RemoveRecords, false); err != nil {
		return PanoramaView{}, err
	}
	current, err := projectPanoramaViewDetail(ctx, tx, actor, view)
	if err != nil {
		return PanoramaView{}, err
	}
	if current.Revision != input.Revision {
		return PanoramaView{}, stalePanoramaViewRevision()
	}
	added, removed, err := applyPanoramaViewMembership(ctx, tx, actor, view, input)
	if err != nil {
		return PanoramaView{}, err
	}
	if added+removed == 0 {
		return current, tx.Commit()
	}
	visible, err := projectPanoramaViewDetail(ctx, tx, actor, view)
	if err != nil {
		return PanoramaView{}, err
	}
	if visible.visibleMembershipCount > current.visibleMembershipCount && visible.visibleMembershipCount > maxFixedViewMembership {
		return PanoramaView{}, conflict("panorama_view_membership_limit", "固定范围全景视图最多包含 5000 项可见工作项")
	}
	err = tx.QueryRowContext(ctx, `UPDATE panorama_views SET revision=revision+1
		WHERE (tenant_id,space_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NULL RETURNING revision`,
		actor.TenantID, view.SpaceID, view.ID, view.rowRevision).Scan(&view.rowRevision)
	if errors.Is(err, sql.ErrNoRows) {
		return PanoramaView{}, stalePanoramaViewRevision()
	}
	if err != nil {
		return PanoramaView{}, err
	}
	if err := s.appendPanoramaViewEvent(ctx, tx, actor, view, "space.panorama_view_updated"); err != nil {
		return PanoramaView{}, err
	}
	visible.rowRevision = view.rowRevision
	return visible, tx.Commit()
}

func panoramaViewForMembership(ctx context.Context, tx *sql.Tx, actor Principal, viewID string) (PanoramaView, error) {
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaView{}, err
	}
	if !view.CanEdit {
		return PanoramaView{}, panoramaViewEditForbidden()
	}
	if view.Scope != viewScopeFixed {
		return PanoramaView{}, conflict("panorama_view_not_fixed", "仅固定范围全景视图可以增删指定工作项")
	}
	return view, nil
}

func lockPanoramaMembershipProjects(ctx context.Context, tx *sql.Tx, actor Principal, sources []PanoramaViewSource,
	input PanoramaViewMembershipInput,
) (map[string]string, error) {
	configured := make(map[string]bool, len(sources))
	for _, source := range sources {
		configured[source.ProjectID] = true
	}
	roles := make(map[string]string)
	for _, refs := range [][]PanoramaViewRecordRef{input.AddRecords, input.RemoveRecords} {
		for _, ref := range refs {
			if !configured[ref.ProjectID] {
				return nil, invalidPanoramaViewMembership()
			}
			roles[ref.ProjectID] = ""
		}
	}
	for _, id := range slices.Sorted(maps.Keys(roles)) {
		_, _, role, err := projectRoleAccess(ctx, tx, actor, id, true)
		if panoramaSourceUnavailable(err) {
			return nil, invalidPanoramaViewMembership()
		}
		if err != nil {
			return nil, err
		}
		roles[id] = role
	}
	return roles, nil
}

func checkPanoramaViewRecords(ctx context.Context, tx *sql.Tx, actor Principal, sources []PanoramaViewSource, roles map[string]string,
	refs []PanoramaViewRecordRef, activeOnly bool,
) error {
	if len(refs) == 0 {
		return nil
	}
	typesByProject := make(map[string][]string)
	for _, source := range sources {
		typesByProject[source.ProjectID] = append(typesByProject[source.ProjectID], source.TypeID)
	}
	idsByProject := make(map[string][]string)
	for _, ref := range refs {
		idsByProject[ref.ProjectID] = append(idsByProject[ref.ProjectID], ref.RecordID)
	}
	for _, projectID := range slices.Sorted(maps.Keys(idsByProject)) {
		allowedTypes, ids := typesByProject[projectID], idsByProject[projectID]
		if len(allowedTypes) == 0 {
			return invalidPanoramaViewMembership()
		}
		role := roles[projectID]
		if role == "" {
			_, _, currentRole, err := projectRoleAccess(ctx, tx, actor, projectID, false)
			if panoramaSourceUnavailable(err) {
				return invalidPanoramaViewMembership()
			}
			if err != nil {
				return err
			}
			role = currentRole
		}
		if err := checkPanoramaProjectRecords(ctx, tx, actor, projectID, role, allowedTypes, ids, activeOnly); err != nil {
			return err
		}
	}
	return nil
}

func checkPanoramaProjectRecords(ctx context.Context, tx *sql.Tx, actor Principal, projectID, role string, typeIDs, ids []string, activeOnly bool) error {
	type item struct{ id, typeID string }
	rows, err := queryRows(ctx, tx, func(row scanner) (item, error) {
		var record item
		err := row.Scan(&record.id, &record.typeID)
		return record, err
	}, `SELECT id,type_id FROM records WHERE (tenant_id,project_id)=($1,$2)
		AND type_id=ANY($3::text[]) AND id=ANY($4::uuid[])`, actor.TenantID, projectID, typeIDs, ids)
	if err != nil {
		return err
	}
	if len(rows) != len(ids) {
		return invalidPanoramaViewMembership()
	}
	byType := make(map[string][]string)
	for _, record := range rows {
		byType[record.typeID] = append(byType[record.typeID], record.id)
	}
	for _, typeID := range slices.Sorted(maps.Keys(byType)) {
		if err := checkFixedViewRecords(ctx, tx, actor, projectID, typeID, role, byType[typeID], activeOnly); err != nil {
			var domain *Error
			if errors.As(err, &domain) && domain.Code == "invalid_fixed_view_membership" {
				return invalidPanoramaViewMembership()
			}
			return err
		}
	}
	return nil
}

func panoramaRecordRefIDs(refs []PanoramaViewRecordRef) ([]string, []string) {
	projects, records := make([]string, len(refs)), make([]string, len(refs))
	for i, ref := range refs {
		projects[i], records[i] = ref.ProjectID, ref.RecordID
	}
	return projects, records
}

func insertPanoramaViewRecords(ctx context.Context, tx *sql.Tx, tenantID, viewID string, refs []PanoramaViewRecordRef) (int64, error) {
	if len(refs) == 0 {
		return 0, nil
	}
	projects, records := panoramaRecordRefIDs(refs)
	result, err := tx.ExecContext(ctx, `INSERT INTO panorama_view_records (tenant_id,view_id,project_id,record_id)
		SELECT $1,$2,selection.project_id,selection.record_id FROM unnest($3::text[],$4::uuid[]) AS selection(project_id,record_id)
		ON CONFLICT DO NOTHING`, tenantID, viewID, projects, records)
	if err != nil {
		return 0, err
	}
	return result.RowsAffected()
}

func applyPanoramaViewMembership(ctx context.Context, tx *sql.Tx, actor Principal, view PanoramaView, input PanoramaViewMembershipInput) (added, removed int64, err error) {
	if len(input.RemoveRecords) != 0 {
		projects, records := panoramaRecordRefIDs(input.RemoveRecords)
		result, err := tx.ExecContext(ctx, `DELETE FROM panorama_view_records roster
			USING unnest($3::text[],$4::uuid[]) AS selection(project_id,record_id)
			WHERE (roster.tenant_id,roster.view_id)=($1,$2)
			AND (roster.project_id,roster.record_id)=(selection.project_id,selection.record_id)`, actor.TenantID, view.ID, projects, records)
		if err != nil {
			return 0, 0, err
		}
		removed, err = result.RowsAffected()
		if err != nil {
			return 0, 0, err
		}
	}
	added, err = insertPanoramaViewRecords(ctx, tx, actor.TenantID, view.ID, input.AddRecords)
	return added, removed, err
}

func prunePanoramaViewRecords(ctx context.Context, tx *sql.Tx, tenantID string, view PanoramaView, next []PanoramaViewSource) error {
	remaining := make(map[[2]string]bool, len(next))
	for _, source := range next {
		remaining[[2]string{source.ProjectID, source.TypeID}] = true
	}
	var removedProjects, removedTypes []string
	for _, source := range view.Sources {
		if !remaining[[2]string{source.ProjectID, source.TypeID}] {
			removedProjects = append(removedProjects, source.ProjectID)
			removedTypes = append(removedTypes, source.TypeID)
		}
	}
	if len(removedProjects) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `DELETE FROM panorama_view_records roster
		USING records record, unnest($3::text[],$4::text[]) AS removed(project_id,type_id)
		WHERE (roster.tenant_id,roster.view_id)=($1,$2)
		AND (record.tenant_id,record.project_id,record.id)=(roster.tenant_id,roster.project_id,roster.record_id)
		AND (record.project_id,record.type_id)=(removed.project_id,removed.type_id)`, tenantID, view.ID, removedProjects, removedTypes)
	return err
}
