package definition

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"

	"github.com/google/uuid"

	definitionbiz "github.com/AsterLabsHQ/aster-server/internal/biz/definition"
	"github.com/AsterLabsHQ/aster-server/internal/biz/definition/configengine"
	platformid "github.com/AsterLabsHQ/aster-server/internal/biz/id"
)

type workItemTypeReuseState struct {
	definitionbiz.WorkItemTypeReuse
	tenant, creator, sourceApprover string
	groupMappings                   map[string]string
	dueAt                           sql.NullTime
	consecutiveFailures             int
}

const workItemTypeReuseColumns = `tenant_id,id,target_project_id,COALESCE(target_type_id,''),source_space_id,
	COALESCE(source_project_id,''),COALESCE(source_template_id,''),source_type_id,source_revision,target_project_revision,
	state,COALESCE(last_issue_code,''),created_at,updated_at,detached_at,created_by_member_id,
	COALESCE(source_approved_by_member_id,''),group_mappings,next_attempt_at,consecutive_failures`

const (
	selectWorkItemTypeReuseSQL     = `SELECT ` + workItemTypeReuseColumns + ` FROM work_item_type_reuses WHERE (tenant_id,target_project_id,id)=($1,$2,$3)`
	selectWorkItemTypeReuseLockSQL = selectWorkItemTypeReuseSQL + ` FOR UPDATE`
)

func scanWorkItemTypeReuse(row scanner) (workItemTypeReuseState, error) {
	var item workItemTypeReuseState
	var groups []byte
	err := row.Scan(&item.tenant, &item.ID, &item.TargetProjectID, &item.TargetTypeID,
		&item.SourceSpaceID, &item.SourceProjectID, &item.SourceTemplateID, &item.SourceTypeID,
		&item.SourceRevision, &item.TargetProjectRevision, &item.State, &item.IssueCode, &item.CreatedAt,
		&item.UpdatedAt, &item.DetachedAt, &item.creator, &item.sourceApprover, &groups, &item.dueAt, &item.consecutiveFailures)
	if err != nil {
		return item, err
	}
	item.SyncStopped = item.State == "blocked" && !item.dueAt.Valid
	item.CreatedAt, item.UpdatedAt = item.CreatedAt.UTC(), item.UpdatedAt.UTC()
	if item.DetachedAt != nil {
		detachedAt := item.DetachedAt.UTC()
		item.DetachedAt = &detachedAt
	}
	return item, json.Unmarshal(groups, &item.groupMappings)
}

func readWorkItemTypeReuse(ctx context.Context, scope configScope, id string, write bool) (workItemTypeReuseState, error) {
	var row *sql.Row
	if write {
		row = scope.tx.QueryRowContext(ctx, selectWorkItemTypeReuseLockSQL, scope.args(id)...)
	} else {
		row = scope.tx.QueryRowContext(ctx, selectWorkItemTypeReuseSQL, scope.args(id)...)
	}
	item, err := scanWorkItemTypeReuse(row)
	if errors.Is(err, sql.ErrNoRows) {
		return item, missing("work_item_type_reuse_not_found", "复用工作项类型不存在或无法访问")
	}
	return item, err
}

func (s *Service) WorkItemTypeReuses(ctx context.Context, actor definitionbiz.Actor, projectID string) ([]definitionbiz.WorkItemTypeReuse, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]definitionbiz.WorkItemTypeReuse, error) {
		if _, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, false); err != nil {
			return nil, err
		}
		rawRows, err := tx.QueryContext(ctx, `SELECT `+workItemTypeReuseColumns+` FROM work_item_type_reuses
			WHERE (tenant_id,target_project_id)=($1,$2) ORDER BY created_at,id`, actor.TenantID(), projectID)
		rows, err := querySpaceRows(rawRows, err, scanWorkItemTypeReuse)
		if err != nil {
			return nil, err
		}
		items := make([]definitionbiz.WorkItemTypeReuse, 0, len(rows))
		for _, row := range rows {
			items = append(items, row.WorkItemTypeReuse)
		}
		return items, nil
	})
}

func normalizeWorkItemTypeReuseInput(input *definitionbiz.CreateWorkItemTypeReuseInput) error {
	input.SourceProjectID, input.SourceTemplateID = strings.TrimSpace(input.SourceProjectID), strings.TrimSpace(input.SourceTemplateID)
	if (input.SourceProjectID == "") == (input.SourceTemplateID == "") || (input.SourceProjectID != "" && !configIdentifier.MatchString(input.SourceProjectID)) ||
		(input.SourceTemplateID != "" && !configIdentifier.MatchString(input.SourceTemplateID)) || !configIdentifier.MatchString(input.SourceTypeID) || len(input.GroupMappings) > 128 {
		return invalid("invalid_work_item_type_reuse", "请选择一个有效的来源项目或模板及其工作项类型")
	}
	for from, to := range input.GroupMappings {
		if !configIdentifier.MatchString(from) || !configIdentifier.MatchString(to) {
			return invalid("invalid_work_item_type_reuse", "权限组映射标识无效")
		}
	}
	return nil
}

func (s *Service) CreateWorkItemTypeReuse(ctx context.Context, actor definitionbiz.Actor, projectID string, input definitionbiz.CreateWorkItemTypeReuseInput) (definitionbiz.WorkItemTypeReuse, error) {
	if actor.IsApplication() {
		return definitionbiz.WorkItemTypeReuse{}, applicationOperationForbidden()
	}
	if err := normalizeWorkItemTypeReuseInput(&input); err != nil {
		return definitionbiz.WorkItemTypeReuse{}, err
	}
	if input.SourceProjectID == projectID {
		return definitionbiz.WorkItemTypeReuse{}, invalid("invalid_work_item_type_reuse", "来源项目须与目标项目不同")
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.WorkItemTypeReuse, error) {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), true); err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		if _, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, true); err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		scope := configScope{service: s, tx: tx, tenant: actor.TenantID(), project: projectID}
		var targetSpace string
		if err := tx.QueryRowContext(ctx, `SELECT space_id FROM projects WHERE (tenant_id,id)=($1,$2)`, scope.args()...).Scan(&targetSpace); err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		request := workItemTypeReuseState{
			tenant:        actor.TenantID(),
			creator:       actor.MemberID(),
			groupMappings: input.GroupMappings,
			WorkItemTypeReuse: definitionbiz.WorkItemTypeReuse{
				TargetProjectID:  projectID,
				SourceProjectID:  input.SourceProjectID,
				SourceTemplateID: input.SourceTemplateID,
				SourceTypeID:     input.SourceTypeID,
			},
		}
		sourceSpace, _, source, err := loadWorkItemTypeReuseSource(ctx, tx, actor, request)
		if err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		if err := scope.checkWorkItemTypeReuseCycle(ctx, input.SourceProjectID, source.Types); err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		state := "active"
		if sourceSpace != targetSpace {
			if _, err := requireSpaceAdmin(ctx, tx, actor, targetSpace, false); err != nil {
				return definitionbiz.WorkItemTypeReuse{}, err
			}
			state = "pending"
		}
		id, err := platformid.NewString()
		if err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		if input.GroupMappings == nil {
			input.GroupMappings = map[string]string{}
		}
		groups, err := json.Marshal(input.GroupMappings)
		if err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		item, err := scanWorkItemTypeReuse(tx.QueryRowContext(ctx, `INSERT INTO work_item_type_reuses
			(tenant_id,target_project_id,id,source_project_id,source_template_id,source_space_id,source_type_id,created_by_member_id,group_mappings,state)
			VALUES ($1,$2,$3,NULLIF($4,''),NULLIF($5,''),$6,$7,$8,$9,$10) ON CONFLICT DO NOTHING RETURNING `+workItemTypeReuseColumns,
			scope.args(id, input.SourceProjectID, input.SourceTemplateID, sourceSpace, input.SourceTypeID, actor.MemberID(), string(groups), state)...))
		if errors.Is(err, sql.ErrNoRows) {
			return definitionbiz.WorkItemTypeReuse{}, conflict("work_item_type_reuse_exists", "项目已经存在该类型的复用关系")
		}
		if err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		if err := appendWorkItemTypeReuseEvent(ctx, scope, actor, "project.type_reuse_created", item); err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		return item.WorkItemTypeReuse, nil
	})
}

func appendWorkItemTypeReuseEvent(ctx context.Context, scope configScope, actor definitionbiz.Actor, event string, item workItemTypeReuseState) error {
	return scope.service.appendProjectEvent(ctx, scope.tx, actor, scope.project, event,
		eventResource{Type: "work_item_type_reuse", ID: item.ID, Revision: item.TargetProjectRevision},
		map[string]any{
			"reuseId": item.ID, "sourceTypeId": item.SourceTypeID, "targetTypeId": item.TargetTypeID,
			"sourceRevision": item.SourceRevision, "state": item.State, "issueCode": item.IssueCode,
		})
}

func (scope configScope) checkWorkItemTypeReuseCycle(ctx context.Context, sourceProjectID string, sourceTypes []ProjectWorkItemType) error {
	if sourceProjectID == "" {
		return nil
	}
	ids := make([]string, 0, len(sourceTypes))
	for _, kind := range sourceTypes {
		ids = append(ids, kind.ID)
	}
	var exists bool
	err := scope.tx.QueryRowContext(ctx, `WITH RECURSIVE sources(project_id,type_id) AS (
		SELECT $3::text,unnest($4::text[]) UNION
		SELECT reuse.source_project_id,component.source_id FROM sources s
		JOIN work_item_type_reuse_components component ON (component.tenant_id,component.target_project_id,component.kind,component.local_id)
			=($1,s.project_id,'type',s.type_id) AND component.claimed
		JOIN work_item_type_reuses reuse ON (reuse.tenant_id,reuse.target_project_id,reuse.id)
			=(component.tenant_id,component.target_project_id,component.reuse_id)
		WHERE reuse.state<>'detached' AND reuse.source_project_id IS NOT NULL
	) SELECT EXISTS(SELECT 1 FROM sources WHERE project_id=$2)`, scope.args(sourceProjectID, ids)...).Scan(&exists)
	if err != nil {
		return err
	}
	if exists {
		return conflict("work_item_type_reuse_cycle", "项目类型复用不能构成循环")
	}
	return nil
}

func loadWorkItemTypeReuseSource(ctx context.Context, tx *sql.Tx, actor definitionbiz.Actor, item workItemTypeReuseState) (string, int64, definitionbiz.ProjectDefinition, error) {
	var space string
	var revision int64
	var canReadRestricted bool
	var definition definitionbiz.ProjectDefinition
	if err := requireTenantMember(ctx, tx, actor); err != nil {
		return "", 0, definition, err
	}
	if item.SourceTemplateID != "" {
		template, err := loadProjectTemplateRoot(ctx, tx, actor, item.SourceTemplateID, false, false)
		if err != nil {
			return "", 0, definition, err
		}
		release, err := scanProjectTemplateRelease(tx.QueryRowContext(ctx, projectTemplateReleaseQuery+` AND revision=$3`,
			actor.TenantID(), template.ID, template.Revision))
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
			actor.TenantID(), space, actor.MemberID()).Scan(&canReadRestricted); err != nil {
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
			actor.TenantID(), item.SourceProjectID, actor.MemberID()).Scan(&space, &projectRevision, &canReadRestricted)
		if errors.Is(err, sql.ErrNoRows) {
			return "", 0, definition, missing("project_not_found", "来源项目不存在或无法访问")
		}
		if err != nil {
			return "", 0, definition, err
		}
		revision, err = currentProjectDefinitionRevision(ctx, tx, actor.TenantID(), item.SourceProjectID, projectRevision)
		if err != nil {
			return "", 0, definition, err
		}
		definition, err = loadProjectDefinition(ctx, tx, actor.TenantID(), item.SourceProjectID, revision)
		if err != nil {
			return "", 0, definition, err
		}
	}
	if item.SourceSpaceID != "" && item.SourceSpaceID != space {
		return "", 0, definition, conflict("work_item_type_reuse_source_changed", "来源空间已经变更")
	}
	portable, err := configengine.ExtractWorkItemTypeReuseClosure(definition, item.SourceTypeID)
	if err != nil {
		return "", 0, definition, err
	}
	if !canReadRestricted {
		if err := authorizeProjectTemplateUse(ctx, tx, actor, definitionbiz.CreateProjectInput{SpaceID: space},
			projectTemplateContents{definition: portable, config: configengine.MaterializeProjectDefinition(portable)}, true); err != nil {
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
	rawRows, err := scope.tx.QueryContext(ctx, `SELECT space_id FROM projects WHERE tenant_id=$1 AND id IN ($2,$3) ORDER BY id COLLATE "C" FOR UPDATE`,
		scope.args(item.SourceProjectID)...)
	spaces, err := querySpaceRows(rawRows, err, func(row scanner) (string, error) {
		var space string
		err := row.Scan(&space)
		return space, err
	})
	if err != nil {
		return err
	}
	spaces = append(spaces, item.SourceSpaceID)
	_, err = scope.tx.ExecContext(ctx, `SELECT id FROM spaces WHERE tenant_id=$1 AND id=ANY($2::text[])
		ORDER BY id COLLATE "C" FOR UPDATE`, scope.tenant, spaces)
	return err
}

func checkWorkItemTypeReuseID(id string) error {
	parsed, err := uuid.Parse(id)
	if err != nil || parsed.Version() != 7 || parsed.String() != id {
		return invalid("invalid_work_item_type_reuse", "工作项类型复用标识无效")
	}
	return nil
}

func (s *Service) IncomingWorkItemTypeReuses(ctx context.Context, actor definitionbiz.Actor, spaceID string) ([]definitionbiz.WorkItemTypeReuse, error) {
	return readSpaceValue(ctx, s, func(tx *sql.Tx) ([]definitionbiz.WorkItemTypeReuse, error) {
		if _, err := requireSpaceAdmin(ctx, tx, actor, spaceID, false); err != nil {
			return nil, err
		}
		rawRows, err := tx.QueryContext(ctx, `SELECT `+workItemTypeReuseColumns+` FROM work_item_type_reuses
			WHERE (tenant_id,source_space_id)=($1,$2) AND state='pending' AND project_scope_is_active(tenant_id,target_project_id)
			ORDER BY created_at,id`, actor.TenantID(), spaceID)
		rows, err := querySpaceRows(rawRows, err, scanWorkItemTypeReuse)
		if err != nil {
			return nil, err
		}
		items := make([]definitionbiz.WorkItemTypeReuse, 0, len(rows))
		for _, row := range rows {
			items = append(items, row.WorkItemTypeReuse)
		}
		return items, nil
	})
}

func (s *Service) ApproveWorkItemTypeReuse(ctx context.Context, actor definitionbiz.Actor, projectID, id string) (definitionbiz.WorkItemTypeReuse, error) {
	if actor.IsApplication() {
		return definitionbiz.WorkItemTypeReuse{}, applicationOperationForbidden()
	}
	if err := checkWorkItemTypeReuseID(id); err != nil {
		return definitionbiz.WorkItemTypeReuse{}, err
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.WorkItemTypeReuse, error) {
		if err := lockTenantDirectory(ctx, tx, actor.TenantID(), false); err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		scope := configScope{service: s, tx: tx, tenant: actor.TenantID(), project: projectID}
		item, err := readWorkItemTypeReuse(ctx, scope, id, false)
		if err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		if _, err := requireSpaceAdmin(ctx, tx, actor, item.SourceSpaceID, false); err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		if err := scope.lockWorkItemTypeReuseEndpoints(ctx, item); err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		if _, err := requireSpaceAdmin(ctx, tx, actor, item.SourceSpaceID, false); err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		var activeProject string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM projects WHERE (tenant_id,id)=($1,$2)
			AND project_scope_is_active(tenant_id,id)`, scope.args()...).Scan(&activeProject); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				err = missing("project_not_found", "目标项目不存在或无法访问")
			}
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		item, err = readWorkItemTypeReuse(ctx, scope, id, true)
		if err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		if item.State != "pending" {
			if item.sourceApprover == actor.MemberID() && item.State != "detached" {
				return item.WorkItemTypeReuse, nil
			}
			return definitionbiz.WorkItemTypeReuse{}, conflict("work_item_type_reuse_not_pending", "当前复用关系无需审批")
		}
		_, _, source, err := loadWorkItemTypeReuseSource(ctx, tx, actor, item)
		if err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		if err := scope.checkWorkItemTypeReuseCycle(ctx, item.SourceProjectID, source.Types); err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		item, err = scanWorkItemTypeReuse(tx.QueryRowContext(ctx, `UPDATE work_item_type_reuses SET state='active',
			source_approved_by_member_id=$4,next_attempt_at=clock_timestamp(),updated_at=clock_timestamp()
			WHERE (tenant_id,target_project_id,id)=($1,$2,$3) RETURNING `+workItemTypeReuseColumns, scope.args(id, actor.MemberID())...))
		if err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		if err := appendWorkItemTypeReuseEvent(ctx, scope, actor, "project.type_reuse_approved", item); err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		return item.WorkItemTypeReuse, nil
	})
}

func (s *Service) DetachWorkItemTypeReuse(ctx context.Context, actor definitionbiz.Actor, projectID, id string) (definitionbiz.WorkItemTypeReuse, error) {
	if actor.IsApplication() {
		return definitionbiz.WorkItemTypeReuse{}, applicationOperationForbidden()
	}
	if err := checkWorkItemTypeReuseID(id); err != nil {
		return definitionbiz.WorkItemTypeReuse{}, err
	}
	return writeSpaceValue(ctx, s, func(tx *sql.Tx) (definitionbiz.WorkItemTypeReuse, error) {
		if _, _, err := manageProjectConfiguration(ctx, tx, actor, projectID, true); err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		scope := configScope{service: s, tx: tx, tenant: actor.TenantID(), project: projectID}
		item, err := readWorkItemTypeReuse(ctx, scope, id, true)
		if err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		if item.State == "detached" {
			return item.WorkItemTypeReuse, nil
		}
		item, err = scanWorkItemTypeReuse(tx.QueryRowContext(ctx, `UPDATE work_item_type_reuses SET state='detached',
			last_issue_code=NULL,detached_at=clock_timestamp(),updated_at=clock_timestamp()
			WHERE (tenant_id,target_project_id,id)=($1,$2,$3) RETURNING `+workItemTypeReuseColumns, scope.args(id)...))
		if err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE work_item_type_reuse_components SET claimed=false
			WHERE (tenant_id,target_project_id,reuse_id)=($1,$2,$3) AND claimed`, scope.args(id)...); err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		if err := appendWorkItemTypeReuseEvent(ctx, scope, actor, "project.type_reuse_detached", item); err != nil {
			return definitionbiz.WorkItemTypeReuse{}, err
		}
		return item.WorkItemTypeReuse, nil
	})
}
