package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/google/uuid"
)

func loadWorkItemTypeReuseSource(ctx context.Context, tx *sql.Tx, actor Principal, item workItemTypeReuseState) (string, int64, ProjectDefinition, error) {
	var space string
	var revision int64
	var canReadRestricted bool
	var definition ProjectDefinition
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return "", 0, definition, err
	}
	if item.SourceTemplateID != "" {
		template, err := loadProjectTemplateRoot(ctx, tx, actor, item.SourceTemplateID, false, false)
		if err != nil {
			return "", 0, definition, err
		}
		release, err := scanProjectTemplateRelease(tx.QueryRowContext(ctx, projectTemplateReleaseQuery+" AND revision=$3",
			actor.TenantID, template.ID, template.Revision))
		if err != nil {
			return "", 0, definition, err
		}
		contents, err := decodeProjectTemplateSnapshot(release.snapshot)
		if err != nil {
			return "", 0, definition, err
		}
		space, revision, definition = template.SpaceID, template.Revision, contents.definition
		if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM space_effective_members
			WHERE (tenant_id,space_id,member_id)=($1,$2,$3) AND role='admin')`,
			actor.TenantID, space, actor.MemberID).Scan(&canReadRestricted); err != nil {
			return "", 0, definition, err
		}
	} else {
		var projectRevision int64
		err := tx.QueryRowContext(ctx, `SELECT p.space_id,p.current_config_revision,
			COALESCE(membership.role='admin',false) OR COALESCE(space.role='admin',false)
			FROM active_projects p
			JOIN tenant_members member ON (member.tenant_id,member.id)=(p.tenant_id,$3) AND member.disabled_at IS NULL
			LEFT JOIN project_members membership ON (membership.tenant_id,membership.project_id,membership.member_id)=(p.tenant_id,p.id,member.id)
			LEFT JOIN space_effective_members space ON (space.tenant_id,space.space_id,space.member_id)=(p.tenant_id,p.space_id,member.id)
			WHERE (p.tenant_id,p.id)=($1,$2) AND (membership.role IS NOT NULL OR space.role='admin')`,
			actor.TenantID, item.SourceProjectID, actor.MemberID).Scan(&space, &projectRevision, &canReadRestricted)
		if errors.Is(err, sql.ErrNoRows) {
			return "", 0, definition, missing("project_not_found", "来源项目不存在或无法访问")
		}
		if err != nil {
			return "", 0, definition, err
		}
		revision, err = currentProjectDefinitionRevision(ctx, tx, actor.TenantID, item.SourceProjectID, projectRevision)
		if err != nil {
			return "", 0, definition, err
		}
		definition, err = loadProjectDefinition(ctx, tx, actor.TenantID, item.SourceProjectID, revision)
		if err != nil {
			return "", 0, definition, err
		}
	}
	if item.SourceSpaceID != "" && item.SourceSpaceID != space {
		return "", 0, definition, conflict("work_item_type_reuse_source_changed", "来源空间已经变更")
	}
	closure, err := workItemTypeReuseClosure(definition, item.SourceTypeID)
	if err != nil {
		return "", 0, definition, err
	}
	var portable ProjectDefinition
	for _, component := range closure {
		appendProjectImportComponent(&portable, component)
	}
	if !canReadRestricted {
		if err := authorizeProjectTemplateUse(ctx, tx, actor, CreateProjectInput{SpaceID: space},
			projectTemplateContents{definition: portable, config: materializeProjectDefinition(portable)}, true); err != nil {
			return "", 0, definition, err
		}
	}
	// Copies own the types created by configured review elements and issues.
	reviewTargets := make(map[string]bool)
	for _, element := range portable.ReviewElements {
		reviewTargets[element.TargetTypeID] = true
	}
	for _, workflow := range portable.Workflows {
		if workflow.NodeFlow == nil {
			continue
		}
		for _, node := range workflow.NodeFlow.Nodes {
			if node.Issues != nil {
				reviewTargets[node.Issues.TypeID] = true
			}
		}
	}
	for _, kind := range portable.Types {
		if kind.ID != item.SourceTypeID && !reviewTargets[kind.ID] {
			return "", 0, definition, conflict("work_item_type_reuse_requires_type_mapping", "来源类型依赖其他工作项类型，需先移除此依赖或配置目标类型映射")
		}
	}
	return space, revision, portable, nil
}

// Lock both authorities before reading the mutable source revision or ACLs.
// Publications wake reuse rows while holding their source lock, so the reuse
// row can only be locked after both endpoint scopes.
func (scope configScope) lockWorkItemTypeReuseEndpoints(ctx context.Context, item workItemTypeReuseState) error {
	if item.SourceTemplateID != "" {
		if _, err := scope.tx.ExecContext(ctx, `SELECT id FROM project_templates WHERE (tenant_id,id)=($1,$2) FOR SHARE`,
			scope.tenant, item.SourceTemplateID); err != nil {
			return err
		}
	}
	spaces, err := queryRows(ctx, scope.tx, func(row scanner) (string, error) {
		var space string
		err := row.Scan(&space)
		return space, err
	}, `SELECT space_id FROM projects WHERE tenant_id=$1 AND id IN ($2,$3) ORDER BY id COLLATE "C" FOR UPDATE`,
		scope.args(item.SourceProjectID)...)
	if err != nil {
		return err
	}
	spaces = append(spaces, item.SourceSpaceID)
	_, err = scope.tx.ExecContext(ctx, `SELECT id FROM spaces WHERE tenant_id=$1 AND id=ANY($2::text[])
		ORDER BY id COLLATE "C" FOR UPDATE`, scope.tenant, spaces)
	return err
}

func workItemTypeReuseClosure(definition ProjectDefinition, typeID string) ([]projectImportComponent, error) {
	components := projectImportComponents(definition)
	index := definitionComponentIndex(components)
	root := ProjectTemplateImportReference{Kind: projectDefinitionType, ID: typeID}
	if _, ok := index[root]; !ok {
		return nil, missing("work_item_type_reuse_source_type_missing", "来源版本不包含要复用的工作项类型")
	}
	_, selected, err := projectImportSelection(index, []ProjectTemplateImportReference{root})
	if err != nil {
		return nil, err
	}
	result := make([]projectImportComponent, 0, len(selected))
	for _, component := range components {
		if !selected[component.Ref] {
			continue
		}
		result = append(result, component)
	}
	return result, nil
}

func checkWorkItemTypeReuseID(id string) error {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.Version() != 7 || parsed.String() != id {
		return invalid("invalid_work_item_type_reuse", "工作项类型复用标识无效")
	}
	return nil
}

func (s *Store) IncomingWorkItemTypeReuses(ctx context.Context, actor Principal, spaceID string) ([]WorkItemTypeReuse, error) {
	tx, err := s.db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
		return nil, err
	}
	rows, err := queryRows(ctx, tx, scanWorkItemTypeReuse, `SELECT `+workItemTypeReuseColumns+` FROM work_item_type_reuses
		WHERE (tenant_id,source_space_id)=($1,$2) AND state='pending' AND project_scope_is_active(tenant_id,target_project_id)
		ORDER BY created_at,id`, actor.TenantID, spaceID)
	if err != nil {
		return nil, err
	}
	items := make([]WorkItemTypeReuse, 0, len(rows))
	for _, row := range rows {
		items = append(items, row.WorkItemTypeReuse)
	}
	return items, tx.Commit()
}

func (s *Store) ApproveWorkItemTypeReuse(ctx context.Context, actor Principal, projectID, id string) (WorkItemTypeReuse, error) {
	if actor.IsApplication() {
		return WorkItemTypeReuse{}, applicationOperationForbidden()
	}
	if err := checkWorkItemTypeReuseID(id); err != nil {
		return WorkItemTypeReuse{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WorkItemTypeReuse{}, err
	}
	defer tx.Rollback()
	if err := lockTenantDirectory(ctx, tx, actor.TenantID, false); err != nil {
		return WorkItemTypeReuse{}, err
	}
	scope := configScope{tx: tx, tenant: actor.TenantID, project: projectID}
	item, err := readWorkItemTypeReuse(ctx, scope, id, false)
	if err != nil {
		return WorkItemTypeReuse{}, err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, item.SourceSpaceID, false); err != nil {
		return WorkItemTypeReuse{}, err
	}
	if err := scope.lockWorkItemTypeReuseEndpoints(ctx, item); err != nil {
		return WorkItemTypeReuse{}, err
	}
	if _, err := requireSpaceAdmin(ctx, tx, actor, item.SourceSpaceID, false); err != nil {
		return WorkItemTypeReuse{}, err
	}
	var activeProject string
	if err := tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2)
		AND project_scope_is_active(tenant_id,id)`, scope.args()...).Scan(&activeProject); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			err = missing("project_not_found", "目标项目不存在或无法访问")
		}
		return WorkItemTypeReuse{}, err
	}
	item, err = readWorkItemTypeReuse(ctx, scope, id, true)
	if err != nil {
		return WorkItemTypeReuse{}, err
	}
	if item.State != "pending" {
		if item.sourceApprover == actor.MemberID && item.State != "detached" {
			return item.WorkItemTypeReuse, tx.Commit()
		}
		return WorkItemTypeReuse{}, conflict("work_item_type_reuse_not_pending", "当前复用关系无需审批")
	}
	_, _, source, err := loadWorkItemTypeReuseSource(ctx, tx, actor, item)
	if err != nil {
		return WorkItemTypeReuse{}, err
	}
	if err := scope.checkWorkItemTypeReuseCycle(ctx, item.SourceProjectID, source.Types); err != nil {
		return WorkItemTypeReuse{}, err
	}
	item, err = scanWorkItemTypeReuse(tx.QueryRowContext(ctx, `UPDATE work_item_type_reuses SET state='active',
		source_approved_by_member_id=$4,next_attempt_at=clock_timestamp(),updated_at=clock_timestamp()
		WHERE (tenant_id,target_project_id,id)=($1,$2,$3) RETURNING `+workItemTypeReuseColumns, scope.args(id, actor.MemberID)...))
	if err != nil {
		return WorkItemTypeReuse{}, err
	}
	if err := appendWorkItemTypeReuseEvent(ctx, scope, actor, "project.type_reuse_approved", item); err != nil {
		return WorkItemTypeReuse{}, err
	}
	return item.WorkItemTypeReuse, tx.Commit()
}

func (s *Store) DetachWorkItemTypeReuse(ctx context.Context, actor Principal, projectID, id string) (WorkItemTypeReuse, error) {
	if actor.IsApplication() {
		return WorkItemTypeReuse{}, applicationOperationForbidden()
	}
	if err := checkWorkItemTypeReuseID(id); err != nil {
		return WorkItemTypeReuse{}, err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return WorkItemTypeReuse{}, err
	}
	defer tx.Rollback()
	if _, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, true); err != nil {
		return WorkItemTypeReuse{}, err
	}
	scope := configScope{tx: tx, tenant: actor.TenantID, project: projectID}
	item, err := readWorkItemTypeReuse(ctx, scope, id, true)
	if err != nil {
		return WorkItemTypeReuse{}, err
	}
	if item.State == "detached" {
		return item.WorkItemTypeReuse, tx.Commit()
	}
	item, err = scanWorkItemTypeReuse(tx.QueryRowContext(ctx, `UPDATE work_item_type_reuses SET state='detached',
		last_issue_code=NULL,detached_at=clock_timestamp(),updated_at=clock_timestamp()
		WHERE (tenant_id,target_project_id,id)=($1,$2,$3) RETURNING `+workItemTypeReuseColumns, scope.args(id)...))
	if err != nil {
		return WorkItemTypeReuse{}, err
	}
	if err := scope.exec(ctx, `UPDATE work_item_type_reuse_components SET claimed=false
		WHERE (tenant_id,target_project_id,reuse_id)=($1,$2,$3) AND claimed`, id); err != nil {
		return WorkItemTypeReuse{}, err
	}
	if err := appendWorkItemTypeReuseEvent(ctx, scope, actor, "project.type_reuse_detached", item); err != nil {
		return WorkItemTypeReuse{}, err
	}
	return item.WorkItemTypeReuse, tx.Commit()
}
