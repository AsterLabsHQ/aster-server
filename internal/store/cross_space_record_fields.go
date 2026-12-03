package store

import (
	"context"
	"database/sql"
	"errors"
	"maps"
	"slices"
	"strings"
)

type CrossSpaceFieldValue struct {
	ProjectID string `json:"projectId"`
	RecordID  string `json:"recordId"`
}

type CrossSpaceFieldLinkGuard struct {
	FieldID                                 string `json:"fieldId"`
	ExpectedConfigRevision                  int64  `json:"expectedConfigRevision"`
	ExpectedCrossSpaceFieldBindingsRevision int64  `json:"expectedCrossSpaceFieldBindingsRevision"`
}

func validateCrossSpaceFieldLinkGuard(field CrossSpaceFieldLinkGuard) error {
	if !configIdentifier.MatchString(field.FieldID) {
		return invalid("invalid_cross_space_field", "请选择有效的跨空间关联字段")
	}
	if field.ExpectedConfigRevision < 1 || field.ExpectedCrossSpaceFieldBindingsRevision < 0 {
		return invalid("invalid_revision", "请选择有效的项目配置和跨空间关联字段绑定修订号")
	}
	return nil
}

func checkCrossSpaceFieldLinkGuard(ctx context.Context, tx *sql.Tx, actor Principal, record crossSpaceLinkRecord, relationID string, guard CrossSpaceFieldLinkGuard) error {
	var revision int64
	err := tx.QueryRowContext(ctx, `SELECT COALESCE(current_config_revision, 0)
		FROM projects WHERE tenant_id = $1 AND id = $2`, actor.TenantID, record.ProjectID).Scan(&revision)
	if err != nil {
		return err
	}
	if revision != guard.ExpectedConfigRevision {
		return conflict("stale_config_revision", "项目配置已更新，请刷新工作项详情")
	}
	snapshot, err := loadCrossSpaceFieldBindings(ctx, tx, actor.TenantID, record.ProjectID)
	if err != nil {
		return err
	}
	if snapshot.Revision != guard.ExpectedCrossSpaceFieldBindingsRevision {
		return conflict("stale_cross_space_field_bindings_revision", "跨空间关联字段绑定已变更，请刷新工作项详情")
	}
	definition, err := loadProjectDefinition(ctx, tx, actor.TenantID, record.ProjectID, revision)
	if err != nil {
		return err
	}
	kind, err := configuredProjectType(definition, record.TypeID)
	if err != nil {
		return maskCrossSpaceLinkMissing(err)
	}
	if crossSpaceFieldRelationIDs(snapshot.Bindings, kind.ID)[guard.FieldID] != relationID ||
		!slices.ContainsFunc(kind.CrossSpaceFields, func(field ProjectCrossSpaceFieldDefinition) bool {
			return field.ID == guard.FieldID && field.applies(crossSpaceFieldDetail, record.flowKey)
		}) {
		return crossSpaceLinkUnavailable()
	}
	return nil
}

const maxCreateCrossSpaceFieldValues = 40

func normalizeCrossSpaceFieldValues(projectID string, input map[string][]CrossSpaceFieldValue) (map[string][]CrossSpaceFieldValue, error) {
	if len(input) == 0 {
		return nil, nil
	}
	if len(input) > maxCreateCrossSpaceFieldValues {
		return nil, invalidCrossSpaceFieldValues()
	}
	result := make(map[string][]CrossSpaceFieldValue, len(input))
	count := 0
	for fieldID, values := range input {
		count += len(values)
		if !configIdentifier.MatchString(fieldID) || values == nil || count > maxCreateCrossSpaceFieldValues {
			return nil, invalidCrossSpaceFieldValues()
		}
		if len(values) == 0 {
			continue
		}
		values = slices.Clone(values)
		slices.SortFunc(values, func(a, b CrossSpaceFieldValue) int {
			if comparison := strings.Compare(a.ProjectID, b.ProjectID); comparison != 0 {
				return comparison
			}
			return strings.Compare(a.RecordID, b.RecordID)
		})
		for i, value := range values {
			if !configIdentifier.MatchString(value.ProjectID) || !ValidWorkItemID(value.RecordID) ||
				value.ProjectID == projectID || (i > 0 && value == values[i-1]) {
				return nil, invalidCrossSpaceFieldValues()
			}
		}
		result[fieldID] = values
	}
	if len(result) == 0 {
		return nil, nil
	}
	return result, nil
}

func invalidCrossSpaceFieldValues() error {
	return invalid("invalid_cross_space_field_values", "跨空间关联字段最多接受 40 个有效且不重复的目标工作项")
}

func (s *Store) writeRecordWithCrossSpaceProjects(ctx context.Context, actor Principal, projectID string,
	values map[string][]CrossSpaceFieldValue, viewAnchorProject string, dateRuleProjects []string, fn func(*sql.Tx, int64, bool, bool) error) error {
	targets := make(map[string]bool)
	for _, endpoints := range values {
		for _, endpoint := range endpoints {
			targets[endpoint.ProjectID] = true
		}
	}
	if viewAnchorProject != "" {
		targets[viewAnchorProject] = true
	}
	return s.writeRecordWithLockedPeerProjects(ctx, actor, projectID, targets, dateRuleProjects, fn)
}

func (s *Store) writeRecordWithLockedPeerProjects(ctx context.Context, actor Principal, projectID string,
	targets map[string]bool, dateRuleProjects []string, fn func(*sql.Tx, int64, bool, bool) error) error {
	if len(targets) == 0 && len(dateRuleProjects) == 0 {
		// Default templates can generate node tasks that depend on the active tenant directory.
		return s.writeProjectWithTenantGuard(ctx, actor, projectID, ApplicationScopeWorkItemsWrite, true, func(tx *sql.Tx, revision int64) error {
			return fn(tx, revision, true, true)
		})
	}
	if automationExecutionForActor(ctx, actor) != nil {
		return applicationOperationForbidden()
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return err
	}
	if len(dateRuleProjects) != 0 {
		if err := lockCreateRecordDateRuleMemberAccount(ctx, tx, actor); err != nil {
			return err
		}
	}
	// Lock admitted projects in one stable order before app scope can lock the
	// installation. Never take a peer project lock after the installation.
	locked, err := lockRecordCreationProjects(ctx, tx, actor, projectID, targets, dateRuleProjects, false)
	if err != nil {
		return err
	}
	if !locked[projectID] {
		revision, _, err := authorizeRecordForm(ctx, tx, actor, projectID, true)
		if err != nil {
			return err
		}
		if revision == 0 {
			return conflict("project_unpublished", "项目配置尚未发布")
		}
		return missing("project_not_found", "项目不存在或无法访问")
	}
	revision, err := projectRevisionForScope(ctx, tx, actor, projectID, ApplicationScopeWorkItemsWrite, true)
	if err != nil {
		return err
	}
	if revision == 0 {
		return conflict("project_unpublished", "项目配置尚未发布")
	}
	// Missing peer grants are surfaced on new commands, after the anchor-only
	// receipt can be safely replayed.
	fieldsLocked := true
	for peer := range targets {
		fieldsLocked = fieldsLocked && locked[peer]
	}
	dateRulesLocked := true
	for _, peer := range dateRuleProjects {
		_, admitted := locked[peer]
		dateRulesLocked = dateRulesLocked && admitted
	}
	if err := fn(tx, revision, fieldsLocked, dateRulesLocked); err != nil {
		return err
	}
	return tx.Commit()
}

// The result maps admitted project IDs to their lock mode. A shared date
// source is readable, while only the anchor and explicit targets can be written.
func lockRecordCreationProjects(ctx context.Context, tx *sql.Tx, actor Principal, anchorProjectID string,
	targets map[string]bool, dateSources []string, importBatch bool,
) (map[string]bool, error) {
	writeLocks := make(map[string]bool, len(targets)+len(dateSources)+1)
	for _, projectID := range dateSources {
		writeLocks[projectID] = false
	}
	for projectID := range targets {
		writeLocks[projectID] = true
	}
	writeLocks[anchorProjectID] = true
	ids := slices.Sorted(maps.Keys(writeLocks))

	projects, identity, member := crossSpaceAccessibleProjects(actor)
	join, active := `JOIN`, `p.deleted_at IS NULL`
	if importBatch {
		// The queued session's anchor is reauthorized after the project lock.
		join, active = `LEFT JOIN`, `project_scope_is_active(p.tenant_id, p.id)`
	}
	query := `WITH ` + projects + ` SELECT p.id FROM projects p ` + join + ` accessible_projects peer ON peer.id = p.id
		WHERE p.tenant_id = $1 AND p.id = ANY($3::text[]) AND ` + active + `
		AND (p.id = $4 OR peer.editor OR ($5::boolean AND peer.id IS NOT NULL))
		AND (` + member + ` = '' OR EXISTS (SELECT 1 FROM tenant_members m WHERE m.tenant_id = $1 AND m.id = ` + member + ` AND m.disabled_at IS NULL))
		ORDER BY p.id COLLATE "C"`
	locked := make(map[string]bool, len(ids))
	// Lock consecutive projects with the same mode as one batch. Splitting
	// into all writers and all readers would invert reciprocal creates.
	for start := 0; start < len(ids); {
		write := writeLocks[ids[start]]
		end := start + 1
		for end < len(ids) && writeLocks[ids[end]] == write {
			end++
		}
		mode := ` FOR SHARE OF p`
		if write {
			mode = ` FOR UPDATE OF p`
		}
		admitted, err := queryRows(ctx, tx, scanRecordCreationProjectID, query+mode,
			actor.TenantID, identity, ids[start:end], anchorProjectID, !write)
		if err != nil {
			return nil, err
		}
		for _, id := range admitted {
			locked[id] = write
		}
		start = end
	}
	return locked, nil
}

func scanRecordCreationProjectID(row scanner) (string, error) {
	var id string
	err := row.Scan(&id)
	return id, err
}

func prepareCrossSpaceFieldLinks(ctx context.Context, access recordAccess, kind ProjectWorkItemType, workflowID string,
	values map[string][]CrossSpaceFieldValue, expectedRevision *int64, attachment *resolvedCrossSpaceViewAttachment) ([]CreateCrossSpaceRecordLinkInput, error) {
	var links []CreateCrossSpaceRecordLinkInput
	if attachment != nil {
		if len(attachment.workflowIDs) != 0 && !slices.Contains(attachment.workflowIDs, workflowID) {
			return nil, crossSpaceLinkUnavailable()
		}
		links = append(links, attachment.link)
	}
	if len(values) == 0 && expectedRevision == nil && !hasRequiredCrossSpaceField(kind, workflowID) {
		return links, nil
	}
	snapshot, err := loadCrossSpaceFieldBindings(ctx, access.tx, access.actor.TenantID, access.projectID)
	if err != nil {
		return nil, err
	}
	if expectedRevision != nil && *expectedRevision != snapshot.Revision {
		return nil, conflict("stale_cross_space_field_bindings_revision", "跨空间关联字段绑定已变更，请刷新表单并重新选择")
	}
	fields := indexBy(kind.CrossSpaceFields, func(field ProjectCrossSpaceFieldDefinition) string { return field.ID })
	bindings := crossSpaceFieldRelationIDs(snapshot.Bindings, kind.ID)
	for id := range values {
		if field, ok := fields[id]; !ok || !field.applies("create", workflowID) {
			return nil, invalid("invalid_cross_space_field", "跨空间关联字段未在当前创建表单或工作流中启用")
		}
	}
	for _, field := range kind.CrossSpaceFields {
		if !field.applies("create", workflowID) {
			continue
		}
		targets := values[field.ID]
		if len(targets) == 0 && !field.RequiredOnCreate {
			continue
		}
		relationID := bindings[field.ID]
		if relationID == "" {
			return nil, conflict("cross_space_field_unbound", "跨空间关联字段缺少项目绑定，请联系项目管理员")
		}
		linkedFromView := attachment != nil && attachment.link.RelationID == relationID
		if len(targets) == 0 && !linkedFromView {
			return nil, invalid("cross_space_field_required", "请填写必填的跨空间关联字段")
		}
		for _, target := range targets {
			if linkedFromView && target.ProjectID == attachment.link.TargetProjectID && target.RecordID == attachment.link.TargetRecordID {
				continue
			}
			revision, _, err := authorizeRecordForm(ctx, access.tx, access.actor, target.ProjectID, true)
			var domain *Error
			if (errors.As(err, &domain) && (domain.Status == 403 || domain.Status == 404)) || (err == nil && revision == 0) {
				return nil, crossSpaceLinkUnavailable()
			}
			if err != nil {
				return nil, err
			}
			links = append(links, CreateCrossSpaceRecordLinkInput{RelationID: relationID, TargetProjectID: target.ProjectID, TargetRecordID: target.RecordID})
		}
	}
	if len(links) > maxCreateCrossSpaceFieldValues {
		return nil, invalidCrossSpaceFieldValues()
	}
	// Separate installations can touch more than one of the same bilateral
	// relations even when their project sets are disjoint.
	slices.SortStableFunc(links, func(a, b CreateCrossSpaceRecordLinkInput) int { return strings.Compare(a.RelationID, b.RelationID) })
	return links, nil
}

func hasRequiredCrossSpaceField(kind ProjectWorkItemType, workflowID string) bool {
	return slices.ContainsFunc(kind.CrossSpaceFields, func(field ProjectCrossSpaceFieldDefinition) bool {
		return field.RequiredOnCreate && field.applies("create", workflowID)
	})
}

func crossSpaceFieldRelationIDs(bindings []ProjectCrossSpaceFieldBinding, typeID string) map[string]string {
	result := make(map[string]string)
	for _, binding := range bindings {
		if binding.TypeID == typeID {
			result[binding.FieldID] = binding.RelationID
		}
	}
	return result
}
