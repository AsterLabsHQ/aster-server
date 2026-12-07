package views

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"slices"
)

func panoramaViewAccessRevisionFor(actor Actor, view PanoramaView, grants ViewAccessSettings) (PanoramaViewAccessRevision, error) {
	state, err := json.Marshal(struct {
		Tenant, Member, View string
		Grants               ViewAccessSettings
	}{
		Tenant: actor.TenantID(), Member: actor.MemberID(), View: view.ID, Grants: grants,
	})
	if err != nil {
		return "", err
	}
	digest := sha256.Sum256(append([]byte("panorama-access:v1\x00"), state...))
	return PanoramaViewAccessRevision(hex.EncodeToString(digest[:])), nil
}

func normalizePanoramaViewAccess(settings ViewAccessSettings) (ViewAccessSettings, error) {
	if settings.Mode != panoramaAccessSpace && settings.Mode != viewAccessRestricted {
		return ViewAccessSettings{}, invalidViewAccess("请选择全空间或指定成员可见")
	}
	return normalizeViewAccessGrants(settings)
}

func initialPanoramaViewAccess(input PanoramaViewInput) (ViewAccessSettings, error) {
	if input.Access == nil {
		return ViewAccessSettings{Mode: panoramaAccessSpace}, nil
	}
	if input.Visibility != "shared" {
		return ViewAccessSettings{}, invalidViewAccess("只有共享全景视图可设置访问权限")
	}
	return normalizePanoramaViewAccess(*input.Access)
}

func lockPanoramaGroupCollaborator(ctx context.Context, tx *sql.Tx, actor Actor, view PanoramaView) error {
	if view.Visibility == "private" || view.CanManageAccess || view.MemberGrantDirect {
		return nil
	}
	rows, err := tx.QueryContext(ctx, `SELECT group_id FROM panorama_view_group_grants WHERE (tenant_id,view_id)=($1,$2) AND role='collaborator'`,
		actor.TenantID(), view.ID)
	groups, err := scanRows(rows, err, func(row scanner) (string, error) {
		var id string
		err := row.Scan(&id)
		return id, err
	})
	if err != nil {
		return err
	}
	allowed, err := matchesPermissionGroup(ctx, tx, actor, permissionGroupScope{spaceID: view.SpaceID}, groups, true)
	if err != nil {
		return err
	}
	if !allowed {
		return panoramaViewEditForbidden()
	}
	return nil
}

func (s *Service) PanoramaViewAccess(ctx context.Context, actor Actor, viewID string) (PanoramaViewAccessInput, error) {
	return readValue(ctx, s, func(tx *sql.Tx) (PanoramaViewAccessInput, error) {
		view, err := manageablePanoramaView(ctx, tx, actor, viewID, false)
		if err != nil {
			return PanoramaViewAccessInput{}, err
		}
		return readPanoramaViewAccess(ctx, tx, actor, view)
	})
}

func (s *Service) UpdatePanoramaViewAccess(ctx context.Context, actor Actor, viewID string, input PanoramaViewAccessInput) (PanoramaViewAccessInput, error) {
	if actor.IsApplication() {
		return PanoramaViewAccessInput{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(viewID) || !ValidPanoramaViewAccessRevision(input.Revision) {
		return PanoramaViewAccessInput{}, invalid("invalid_panorama_view_revision", "请选择有效的全景视图和当前修订号")
	}
	settings, err := normalizePanoramaViewAccess(input.ViewAccessSettings)
	if err != nil {
		return PanoramaViewAccessInput{}, err
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (PanoramaViewAccessInput, error) {
		if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
			return PanoramaViewAccessInput{}, err
		}
		view, err := manageablePanoramaView(ctx, tx, actor, viewID, true)
		if err != nil {
			return PanoramaViewAccessInput{}, err
		}
		current, err := readPanoramaViewAccess(ctx, tx, actor, view)
		if err != nil {
			return PanoramaViewAccessInput{}, err
		}
		if current.Revision != input.Revision {
			return PanoramaViewAccessInput{}, stalePanoramaViewRevision()
		}
		if settings.GroupGrants == nil {
			settings.GroupGrants = current.GroupGrants
		}
		if err := validateViewAccessLimit(settings); err != nil {
			return PanoramaViewAccessInput{}, err
		}
		if current.Mode == settings.Mode && slices.Equal(current.Grants, settings.Grants) && slices.Equal(current.GroupGrants, settings.GroupGrants) {
			return current, nil
		}
		if err := replacePanoramaViewGrants(ctx, tx, actor.TenantID(), view, current.ViewAccessSettings, settings); err != nil {
			return PanoramaViewAccessInput{}, err
		}
		withdrawNavigation := view.WorkloadNavigationPublished && !panoramaWorkloadNavigationAccessEligible(settings)
		err = tx.QueryRowContext(ctx, `UPDATE panorama_views SET access_mode=$5,revision=revision+1,
			settings=CASE WHEN $6::boolean THEN settings-'workloadNavigationPublished' ELSE settings END
			WHERE (tenant_id,space_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NULL RETURNING revision`,
			actor.TenantID(), view.SpaceID, view.ID, view.RowRevision, settings.Mode, withdrawNavigation).Scan(&view.RowRevision)
		if errors.Is(err, sql.ErrNoRows) {
			return PanoramaViewAccessInput{}, stalePanoramaViewRevision()
		}
		if err != nil {
			return PanoramaViewAccessInput{}, err
		}
		if err := s.appendPanoramaViewEvent(ctx, tx, actor, view, "space.panorama_view_updated"); err != nil {
			return PanoramaViewAccessInput{}, err
		}
		view.AccessMode = settings.Mode
		return readPanoramaViewAccess(ctx, tx, actor, view)
	})
}

func manageablePanoramaView(ctx context.Context, tx *sql.Tx, actor Actor, viewID string, write bool) (PanoramaView, error) {
	view, err := findPanoramaView(ctx, tx, actor, viewID)
	if err != nil {
		return PanoramaView{}, err
	}
	if view.Visibility != "shared" {
		return PanoramaView{}, invalidViewAccess("只有共享全景视图可设置访问权限")
	}
	if !view.CanManageAccess {
		return PanoramaView{}, forbidden("space_admin_required", "需要空间管理员权限")
	}
	authorization, err := panoramaSpaceScope(tx, actor, view.SpaceID, "panorama_view.manage_access")
	if err != nil {
		return PanoramaView{}, err
	}
	if !write {
		return view, nil
	}
	if _, err := requireSpaceAdmin(ctx, authorization.Transaction(), actor, authorization.SpaceID(), true); err != nil {
		return PanoramaView{}, err
	}
	return findPanoramaView(ctx, tx, actor, viewID)
}

func readPanoramaViewAccess(ctx context.Context, tx *sql.Tx, actor Actor, view PanoramaView) (PanoramaViewAccessInput, error) {
	settings, err := loadPanoramaViewAccessSettings(ctx, tx, actor.TenantID(), view)
	if err != nil {
		return PanoramaViewAccessInput{}, err
	}
	revision, err := panoramaViewAccessRevisionFor(actor, view, settings)
	return PanoramaViewAccessInput{Revision: revision, ViewAccessSettings: settings}, err
}

func loadPanoramaViewAccessSettings(ctx context.Context, tx *sql.Tx, tenantID string, view PanoramaView) (ViewAccessSettings, error) {
	memberRows, err := tx.QueryContext(ctx, `SELECT member_id,role FROM panorama_view_member_grants
		WHERE (tenant_id,view_id)=($1,$2) ORDER BY member_id COLLATE "C"`, tenantID, view.ID)
	members, err := scanRows(memberRows, err, func(row scanner) (ViewAccessGrant, error) {
		var grant ViewAccessGrant
		err := row.Scan(&grant.MemberID, &grant.Role)
		return grant, err
	})
	if err != nil {
		return ViewAccessSettings{}, err
	}
	groupRows, err := tx.QueryContext(ctx, `SELECT group_id,role FROM panorama_view_group_grants
		WHERE (tenant_id,view_id)=($1,$2) ORDER BY group_id COLLATE "C"`, tenantID, view.ID)
	groups, err := scanRows(groupRows, err, func(row scanner) (ViewAccessGroupGrant, error) {
		var grant ViewAccessGroupGrant
		err := row.Scan(&grant.GroupID, &grant.Role)
		return grant, err
	})
	if err != nil {
		return ViewAccessSettings{}, err
	}
	return ViewAccessSettings{Mode: view.AccessMode, Grants: members, GroupGrants: groups}, nil
}

func replacePanoramaViewGrants(ctx context.Context, tx *sql.Tx, tenantID string, view PanoramaView, current, settings ViewAccessSettings) error {
	if !slices.Equal(current.Grants, settings.Grants) {
		if err := replacePanoramaMemberGrants(ctx, tx, tenantID, view, current.Grants, settings.Grants); err != nil {
			return err
		}
	}
	if !slices.Equal(current.GroupGrants, settings.GroupGrants) {
		return replacePanoramaGroupGrants(ctx, tx, tenantID, view, current.GroupGrants, settings.GroupGrants)
	}
	return nil
}

func replacePanoramaMemberGrants(ctx context.Context, tx *sql.Tx, tenantID string, view PanoramaView, previous, grants []ViewAccessGrant) error {
	before := indexBy(previous, func(grant ViewAccessGrant) string { return grant.MemberID })
	ids, roles, changed := make([]string, len(grants)), make([]string, len(grants)), make([]string, 0, len(grants))
	for i, grant := range grants {
		ids[i], roles[i] = grant.MemberID, grant.Role
		if before[grant.MemberID].Role != grant.Role {
			changed = append(changed, grant.MemberID)
		}
	}
	if len(changed) != 0 {
		var count int
		if err := tx.QueryRowContext(ctx, `SELECT count(*) FROM space_effective_members
			WHERE (tenant_id,space_id)=($1,$2) AND member_id=ANY($3::text[])`, tenantID, view.SpaceID, changed).Scan(&count); err != nil {
			return err
		}
		if count != len(changed) {
			return invalidViewAccess("新增或修改授权时须选择当前空间的有效成员")
		}
	}
	if len(previous) != 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM panorama_view_member_grants WHERE (tenant_id,view_id)=($1,$2)`, tenantID, view.ID); err != nil {
			return err
		}
	}
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO panorama_view_member_grants (tenant_id,view_id,member_id,role)
		SELECT $1,$2,grant_row.member_id,grant_row.role FROM unnest($3::text[],$4::text[]) AS grant_row(member_id,role)`,
		tenantID, view.ID, ids, roles)
	return err
}

func replacePanoramaGroupGrants(ctx context.Context, tx *sql.Tx, tenantID string, view PanoramaView, previous, grants []ViewAccessGroupGrant) error {
	ids, roles := make([]string, len(grants)), make([]string, len(grants))
	for i, grant := range grants {
		ids[i], roles[i] = grant.GroupID, grant.Role
	}
	if len(ids) != 0 {
		if err := validatePanoramaViewGroups(ctx, tx, tenantID, view.SpaceID, ids, previous, grants); err != nil {
			return err
		}
	}
	if len(previous) != 0 {
		if _, err := tx.ExecContext(ctx, `DELETE FROM panorama_view_group_grants WHERE (tenant_id,view_id)=($1,$2)`, tenantID, view.ID); err != nil {
			return err
		}
	}
	if len(ids) == 0 {
		return nil
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO panorama_view_group_grants (tenant_id,view_id,group_id,role)
		SELECT $1,$2,grant_row.group_id,grant_row.role FROM unnest($3::text[],$4::text[]) AS grant_row(group_id,role)`,
		tenantID, view.ID, ids, roles)
	return err
}

func validatePanoramaViewGroups(ctx context.Context, tx *sql.Tx, tenantID, spaceID string, ids []string, previous, grants []ViewAccessGroupGrant) error {
	type groupState struct {
		id     string
		active bool
	}
	rows, err := tx.QueryContext(ctx, `SELECT id,active FROM tenant_permission_groups WHERE tenant_id=$1 AND id=ANY($3::text[])
		AND (space_id IS NULL OR space_id=$2) ORDER BY id COLLATE "C" FOR SHARE`, tenantID, spaceID, ids)
	groups, err := scanRows(rows, err, func(row scanner) (groupState, error) {
		var group groupState
		err := row.Scan(&group.id, &group.active)
		return group, err
	})
	if err != nil {
		return err
	}
	before := indexBy(previous, func(grant ViewAccessGroupGrant) string { return grant.GroupID })
	desired := indexBy(grants, func(grant ViewAccessGroupGrant) string { return grant.GroupID })
	if len(groups) != len(grants) || slices.ContainsFunc(groups, func(group groupState) bool {
		return !group.active && before[group.id].Role != desired[group.id].Role
	}) {
		return invalidViewAccess("请选择当前租户或所属空间的用户组，新增或修改授权时用户组须已启用")
	}
	return nil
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

func panoramaSourceUnavailable(err error) bool {
	var domain *Error
	return errors.As(err, &domain) && (domain.Code == "project_not_found" || domain.Code == "project_unpublished" || domain.Code == "insufficient_scope")
}

func (s *Service) UpdatePanoramaViewMembership(ctx context.Context, actor Actor, viewID string, input PanoramaViewMembershipInput) (PanoramaView, error) {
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
	return writeValue(ctx, s, func(tx *sql.Tx) (PanoramaView, error) {
		if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
			return PanoramaView{}, err
		}
		view, err := panoramaViewForMembership(ctx, tx, actor, viewID)
		if err != nil {
			return PanoramaView{}, err
		}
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
		if err := s.collaborators.PanoramaViews.CheckViewRecords(ctx, tx, actor, view.Sources, roles, input.AddRecords, true); err != nil {
			return PanoramaView{}, err
		}
		if err := s.collaborators.PanoramaViews.CheckViewRecords(ctx, tx, actor, view.Sources, roles, input.RemoveRecords, false); err != nil {
			return PanoramaView{}, err
		}
		current, err := s.collaborators.PanoramaViews.ProjectDetail(ctx, tx, actor, view)
		if err != nil {
			return PanoramaView{}, err
		}
		if current.Revision != input.Revision {
			return PanoramaView{}, stalePanoramaViewRevision()
		}
		added, removed, err := applyPanoramaViewMembership(ctx, tx, actor.TenantID(), view, input)
		if err != nil {
			return PanoramaView{}, err
		}
		if added+removed == 0 {
			return current, nil
		}
		visible, err := s.collaborators.PanoramaViews.ProjectDetail(ctx, tx, actor, view)
		if err != nil {
			return PanoramaView{}, err
		}
		if visible.VisibleMembershipCount > current.VisibleMembershipCount && visible.VisibleMembershipCount > maxFixedViewMembership {
			return PanoramaView{}, conflict("panorama_view_membership_limit", "固定范围全景视图最多包含 5000 项可见工作项")
		}
		err = tx.QueryRowContext(ctx, `UPDATE panorama_views SET revision=revision+1
			WHERE (tenant_id,space_id,id,revision)=($1,$2,$3,$4) AND deleted_at IS NULL RETURNING revision`,
			actor.TenantID(), view.SpaceID, view.ID, view.RowRevision).Scan(&view.RowRevision)
		if errors.Is(err, sql.ErrNoRows) {
			return PanoramaView{}, stalePanoramaViewRevision()
		}
		if err != nil {
			return PanoramaView{}, err
		}
		if err := s.appendPanoramaViewEvent(ctx, tx, actor, view, "space.panorama_view_updated"); err != nil {
			return PanoramaView{}, err
		}
		visible.RowRevision = view.RowRevision
		return visible, nil
	})
}

func panoramaViewForMembership(ctx context.Context, tx *sql.Tx, actor Actor, viewID string) (PanoramaView, error) {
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

func lockPanoramaMembershipProjects(ctx context.Context, tx *sql.Tx, actor Actor, sources []PanoramaViewSource, input PanoramaViewMembershipInput) (map[string]string, error) {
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

func applyPanoramaViewMembership(ctx context.Context, tx *sql.Tx, tenantID string, view PanoramaView, input PanoramaViewMembershipInput) (added, removed int64, err error) {
	if len(input.RemoveRecords) != 0 {
		projects, records := panoramaRecordRefIDs(input.RemoveRecords)
		result, err := tx.ExecContext(ctx, `DELETE FROM panorama_view_records roster
			USING unnest($3::text[],$4::uuid[]) AS selection(project_id,record_id)
			WHERE (roster.tenant_id,roster.view_id)=($1,$2)
			AND (roster.project_id,roster.record_id)=(selection.project_id,selection.record_id)`, tenantID, view.ID, projects, records)
		if err != nil {
			return 0, 0, err
		}
		removed, err = result.RowsAffected()
		if err != nil {
			return 0, 0, err
		}
	}
	added, err = insertPanoramaViewRecords(ctx, tx, tenantID, view.ID, input.AddRecords)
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

func authorizePanoramaWorkloadPinScope(actor Actor, id string) error {
	if actor.IsApplication() {
		return applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(id) {
		return invalid("invalid_panorama_workload_pin", "请选择有效的空间或人员排期视图")
	}
	return nil
}

func (s *Service) PanoramaWorkloadViewPins(ctx context.Context, actor Actor, spaceID string) ([]PanoramaWorkloadViewPin, error) {
	if err := authorizePanoramaWorkloadPinScope(actor, spaceID); err != nil {
		return nil, err
	}
	return readValue(ctx, s, func(tx *sql.Tx) ([]PanoramaWorkloadViewPin, error) {
		if _, err := spaceAccess(ctx, tx, actor, spaceID, false); err != nil {
			return nil, err
		}
		type candidate struct {
			pin      PanoramaWorkloadViewPin
			settings panoramaViewSettingsData
		}
		rows, err := tx.QueryContext(ctx, `WITH visible AS (`+panoramaViewSelectSQL+`
			AND v.space_id=$3 AND jsonb_typeof(v.settings->'workloadTimelineDefaults')='object'
		) SELECT visible.id,visible.space_id,visible.settings->>'name',pin.pinned_at,visible.settings
		FROM panorama_workload_view_pins pin JOIN visible ON visible.id=pin.view_id
		WHERE (pin.tenant_id,pin.member_id)=($1,$2)
		ORDER BY pin.pinned_at DESC,pin.view_id COLLATE "C"`, actor.TenantID(), actor.MemberID(), spaceID)
		candidates, err := scanRows(rows, err, func(row scanner) (candidate, error) {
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
		pins := make([]PanoramaWorkloadViewPin, 0, len(candidates))
		for _, entry := range candidates {
			view := PanoramaView{PanoramaViewInput: entry.settings.PanoramaViewInput, ID: entry.pin.ViewID}
			view.SpaceID = entry.pin.SpaceID
			available, err := s.collaborators.PanoramaViews.ReadableWorkloadDefaults(ctx, tx, actor, view)
			if err != nil {
				return nil, err
			}
			if available {
				pins = append(pins, entry.pin)
			}
		}
		return pins, nil
	})
}

func (s *Service) PinPanoramaWorkloadView(ctx context.Context, actor Actor, viewID string) (PanoramaWorkloadViewPin, error) {
	if err := authorizePanoramaWorkloadPinScope(actor, viewID); err != nil {
		return PanoramaWorkloadViewPin{}, err
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (PanoramaWorkloadViewPin, error) {
		if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
			return PanoramaWorkloadViewPin{}, err
		}
		_, err := scanPanoramaView(tx.QueryRowContext(ctx, panoramaViewSelectSQL+` AND v.id=$3 FOR SHARE OF v`,
			actor.TenantID(), actor.MemberID(), viewID))
		if errors.Is(err, sql.ErrNoRows) {
			return PanoramaWorkloadViewPin{}, panoramaViewMissing()
		}
		if err != nil {
			return PanoramaWorkloadViewPin{}, err
		}
		view, err := findPanoramaView(ctx, tx, actor, viewID)
		if err != nil {
			return PanoramaWorkloadViewPin{}, err
		}
		available, err := s.collaborators.PanoramaViews.ReadableWorkloadDefaults(ctx, tx, actor, view)
		if err != nil {
			return PanoramaWorkloadViewPin{}, err
		}
		if !available {
			return PanoramaWorkloadViewPin{}, panoramaWorkloadDefaultsUnavailable()
		}
		pin := PanoramaWorkloadViewPin{ViewID: view.ID, SpaceID: view.SpaceID, Name: view.Name}
		err = tx.QueryRowContext(ctx, `INSERT INTO panorama_workload_view_pins AS pin (tenant_id,member_id,view_id) VALUES ($1,$2,$3)
			ON CONFLICT (tenant_id,member_id,view_id) DO UPDATE SET pinned_at=pin.pinned_at
			RETURNING pinned_at`, actor.TenantID(), actor.MemberID(), view.ID).Scan(&pin.PinnedAt)
		if err != nil {
			return PanoramaWorkloadViewPin{}, err
		}
		pin.PinnedAt = pin.PinnedAt.UTC()
		return pin, nil
	})
}

func (s *Service) UnpinPanoramaWorkloadView(ctx context.Context, actor Actor, viewID string) error {
	if err := authorizePanoramaWorkloadPinScope(actor, viewID); err != nil {
		return err
	}
	return s.tx.ReadWrite(ctx, func(tx *sql.Tx) error {
		if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
			return err
		}
		if err := requireTenantMember(ctx, tx, actor); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `DELETE FROM panorama_workload_view_pins WHERE (tenant_id,member_id,view_id)=($1,$2,$3)`,
			actor.TenantID(), actor.MemberID(), viewID)
		return err
	})
}

func panoramaWorkloadNavigationAccessEligible(settings ViewAccessSettings) bool {
	return settings.Mode == panoramaAccessSpace &&
		!slices.ContainsFunc(settings.Grants, func(grant ViewAccessGrant) bool { return grant.Role == "collaborator" }) &&
		!slices.ContainsFunc(settings.GroupGrants, func(grant ViewAccessGroupGrant) bool { return grant.Role == "collaborator" })
}

func (s *Service) SetPanoramaWorkloadNavigation(ctx context.Context, actor Actor, viewID string, input PanoramaWorkloadNavigationPublication) (PanoramaWorkloadNavigationPublication, error) {
	if actor.IsApplication() {
		return PanoramaWorkloadNavigationPublication{}, applicationOperationForbidden()
	}
	if !configIdentifier.MatchString(viewID) || !ValidPanoramaSettingsRevision(input.Revision) {
		return PanoramaWorkloadNavigationPublication{}, invalid("invalid_panorama_view_revision", "请选择有效的全景视图和当前修订号")
	}
	return writeValue(ctx, s, func(tx *sql.Tx) (PanoramaWorkloadNavigationPublication, error) {
		if err := lockPanoramaTenant(ctx, tx, actor); err != nil {
			return PanoramaWorkloadNavigationPublication{}, err
		}
		view, err := manageablePanoramaView(ctx, tx, actor, viewID, true)
		if err != nil {
			return PanoramaWorkloadNavigationPublication{}, err
		}
		current, err := s.collaborators.PanoramaViews.ProjectDetail(ctx, tx, actor, view)
		if err != nil {
			return PanoramaWorkloadNavigationPublication{}, err
		}
		if current.Revision != input.Revision {
			return PanoramaWorkloadNavigationPublication{}, stalePanoramaViewRevision()
		}
		if input.Published {
			access, err := loadPanoramaViewAccessSettings(ctx, tx, actor.TenantID(), view)
			if err != nil {
				return PanoramaWorkloadNavigationPublication{}, err
			}
			if !current.HasWorkloadTimelineDefaults || !panoramaWorkloadNavigationAccessEligible(access) {
				return PanoramaWorkloadNavigationPublication{}, conflict("panorama_workload_navigation_ineligible", "空间导航须使用已保存排期设置且全空间可见、仅空间管理员可编辑的共享视图")
			}
		}
		if current.WorkloadNavigationPublished == input.Published {
			return input, nil
		}
		err = tx.QueryRowContext(ctx, `UPDATE panorama_views SET revision=revision+1,
			settings=CASE WHEN $5::boolean THEN jsonb_set(settings,'{workloadNavigationPublished}','true'::jsonb)
				ELSE settings-'workloadNavigationPublished' END
			WHERE (tenant_id,space_id,id,revision)=($1,$2,$3,$4) RETURNING revision`,
			actor.TenantID(), view.SpaceID, view.ID, view.RowRevision, input.Published).Scan(&view.RowRevision)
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
		projected, err := s.collaborators.PanoramaViews.ProjectDetail(ctx, tx, actor, view)
		if err != nil {
			return PanoramaWorkloadNavigationPublication{}, err
		}
		return PanoramaWorkloadNavigationPublication{Revision: projected.Revision, Published: projected.WorkloadNavigationPublished}, nil
	})
}
